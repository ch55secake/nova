package remote

import (
	"context"
	"fmt"
	"io"

	"github.com/ch55secake/nova/internal/worker"
)

// Overflow owns the provider lease until the callback returns. Only the
// winning reservation can proceed to inventory transfer and execution.
type Overflow func(context.Context, io.Writer, func(Fallback) error) error

type openCandidate func(context.Context, Fallback) (*session, error)

func (s *session) reserve(parent context.Context, fallback *Fallback, overflow Overflow, open openCandidate) (*session, string, func(), error) {
	ctx, stop := context.WithCancel(parent)
	saturated := make(chan struct{})
	wait := func() (*session, error) {
		if fallback == nil {
			close(saturated)
			return s, s.waitForSlot()
		}
		return s.compete(ctx, stop, func() (*session, error) {
			next, err := open(ctx, *fallback)
			if err != nil || next.offer == worker.Busy {
				close(saturated)
			}
			return next, err
		})
	}
	if overflow == nil {
		chosen, err := wait()
		return chosen, "", stop, err
	}
	type result struct {
		session *session
		name    string
		err     error
	}
	permanent := make(chan result, 1)
	go func() {
		winner, err := wait()
		permanent <- result{session: winner, err: err}
	}()
	select {
	case r := <-permanent:
		return r.session, "", stop, r.err
	case <-saturated:
	}
	// The competition may cancel its fallback context when the primary
	// wins. The provider has its own lifetime, including when it wins.
	cloudCtx, cancel := context.WithCancel(parent)
	offer := make(chan result)
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := overflow(cloudCtx, s.Stderr, func(f Fallback) error {
			c, err := open(cloudCtx, f)
			if err != nil {
				return err
			}
			if err := c.waitForSlot(); err != nil {
				return c.finish(err)
			}
			select {
			case <-cloudCtx.Done():
				return c.finish(cloudCtx.Err())
			case offer <- result{session: c, name: f.Name}:
				<-release
				return nil
			}
		})
		if err != nil && cloudCtx.Err() == nil {
			_, _ = fmt.Fprintf(s.Stderr, "nova: overflow: %v\n", err)
		}
	}()
	select {
	case r := <-permanent:
		cancel()
		// Start the permanent build immediately, even during provider cleanup.
		return r.session, "", func() { stop(); <-done }, r.err
	case r := <-offer:
		stop()
		s.cancel()
		loser := <-permanent
		_ = loser.session.finish(context.Canceled)
		return r.session, r.name, func() { close(release); <-done; cancel() }, nil
	}
}
