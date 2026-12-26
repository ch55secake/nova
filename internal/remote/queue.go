package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
)

type Fallback struct {
	Name    string
	Client  SSH
	MaxJobs int
}

var errUnavailable = errors.New("builder unavailable")

func (f Fallback) open(ctx context.Context, stderr io.Writer, req worker.Request) (*session, error) {
	client := f.Client
	client.Stderr = stderr
	deployCtx, cancel := context.WithTimeout(ctx, time.Minute)
	d, err := client.deployCommand(deployCtx, req.Argv)
	cancel()
	if err != nil {
		if client.admission != nil && errors.Is(err, errUnavailable) {
			client.admission.Status = string(worker.Unavailable)
		}
		return nil, err
	}
	req.Fallback, req.MaxJobs = true, f.MaxJobs
	return client.start(ctx, d, req)
}

func (s *session) readOffer() error {
	var offer worker.SlotOffer
	for {
		if err := s.dec.Decode(&offer); err != nil {
			return fmt.Errorf("reserve slot on %s: %w", s.Host, err)
		}
		if offer.Status != worker.Pressure || s.probe == nil {
			break
		}
		select {
		case s.probe.replies <- offer.Sustained:
		default: // a late reply after the probe was withdrawn
		}
		offer = worker.SlotOffer{}
	}
	if offer.Status == worker.Busy && s.req.Origin != "" && s.offer == "" {
		s.probe = &queueProbe{enc: s.enc, replies: make(chan time.Duration, 1)}
	}
	if a := s.admission; a != nil {
		if s.offer == "" {
			a.Limit, a.Used = offer.Queue.Limit, offer.Queue.Used
			a.Ahead, a.Reason = offer.Queue.Ahead, offer.Queue.Reason
			a.OtherHosts = offer.Queue.OtherHosts
		}
		a.Status = string(offer.Status)
	}
	s.offer, s.hint = offer.Status, offer.Hint
	switch s.offer {
	case worker.Reserved, worker.Busy:
		return nil
	case worker.Unavailable:
		if s.admission != nil {
			s.admission.Failure = "command lookup"
		}
		return fmt.Errorf("%w: %q missing on %s", errUnavailable, s.req.Argv[0], s.Host)
	case worker.LowSpace:
		return fmt.Errorf("%w: %s below %d GiB free after cleanup; check nova storage", errUnavailable, s.Host, s.req.Storage.FreeGiB)
	case worker.MissingTool:
		return fmt.Errorf("%w: check executables %v on %s", errUnavailable, s.req.Tools, s.Host)
	default:
		return fmt.Errorf("unexpected reservation response from %s: %q", s.Host, s.offer)
	}
}

func (s *session) waitForSlot() error {
	if s.offer == worker.Busy {
		if s.probe != nil {
			defer s.probe.finish()
		}
		if err := s.readOffer(); err != nil {
			return err
		}
	}
	if s.offer != worker.Reserved {
		return fmt.Errorf("expected a reservation on %s, got %q", s.Host, s.offer)
	}
	return nil
}

// Only a busy primary opens a second connection. Both workers wait on
// their own locks. Reap the loser before sending the winner any files.
func (s *session) compete(ctx context.Context, stop context.CancelFunc, open func() (*session, error)) (*session, error) {
	busyHint := s.hint
	primary := make(chan error, 1)
	go func() { primary <- s.waitForSlot() }()
	type result struct {
		session *session
		err     error
	}
	other := make(chan result, 1)
	go func() {
		next, err := open()
		if err == nil {
			next.wasBusy = next.offer == worker.Busy
			err = next.waitForSlot()
		}
		other <- result{next, err}
	}()

	select {
	case err := <-primary:
		if errors.Is(err, errUnavailable) {
			r := <-other
			if r.err == nil {
				_ = s.finish(err)
				return r.session, nil
			}
			if r.session != nil {
				_ = r.session.finish(r.err)
			}
			return s, err
		}
		stop()
		if r := <-other; r.session != nil {
			_ = r.session.finish(context.Canceled)
		}
		return s, err
	case r := <-other:
		if r.err != nil {
			if r.session != nil {
				_ = r.session.finish(r.err)
			}
			if ctx.Err() == nil && !errors.Is(r.err, errUnavailable) {
				_, _ = fmt.Fprintf(s.Stderr, "nova: fallback unavailable; waiting on %s: %v\n", s.Host, r.err)
			}
			return s, <-primary
		}
		return s.pickReserved(ctx, stop, r.session, primary, busyHint), nil
	}
}

// The fallback holds a slot but receives no inventory until the decision
// is final. A later reservation must confirm the exact busy replica hint.
func (s *session) pickReserved(ctx context.Context, stop context.CancelFunc, other *session, primary <-chan error, busyHint build.WorkspaceHint) *session {
	if s.Affinity != nil && !other.wasBusy {
		start := time.Now()
		a := s.Affinity(ctx, s.platform, busyHint, other.platform, other.hint)
		if a != nil && a.Limit > 0 {
			select {
			case err := <-primary:
				a.Waited = time.Since(start)
				if err == nil && s.hint == busyHint {
					stop()
					_ = other.finish(context.Canceled)
					return s
				}
				_ = s.finish(context.Canceled)
				return other
			case <-time.After(a.Limit - time.Since(start)):
			case <-ctx.Done():
			}
			a.Waited = time.Since(start)
		}
	}
	s.cancel()
	<-primary
	_ = s.finish(context.Canceled)
	return other
}
