package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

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
	d, err := client.Deploy(deployCtx)
	cancel()
	if err != nil {
		return nil, err
	}
	req.Fallback, req.MaxJobs = true, f.MaxJobs
	return client.start(ctx, d, req)
}

func (s *session) readOffer() error {
	if err := s.dec.Decode(&s.offer); err != nil {
		return fmt.Errorf("reserve slot on %s: %w", s.Host, err)
	}
	switch s.offer {
	case worker.Reserved, worker.Busy:
		return nil
	case worker.Unavailable:
		return fmt.Errorf("%w: %q missing on %s", errUnavailable, s.req.Argv[0], s.Host)
	case worker.LowSpace:
		return fmt.Errorf("%w: %s below %d GiB free after cleanup; check nova storage", errUnavailable, s.Host, s.req.Storage.FreeGiB)
	default:
		return fmt.Errorf("unexpected reservation response from %s: %q", s.Host, s.offer)
	}
}

func (s *session) waitForSlot() error {
	if s.offer == worker.Busy {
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
		s.cancel()
		<-primary
		_ = s.finish(context.Canceled)
		return r.session, nil
	}
}
