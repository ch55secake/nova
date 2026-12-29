package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/ch55secake/nova/internal/worker"
)

// Overflow owns the provider lease until the callback returns. Only the
// winning reservation can proceed to inventory transfer and execution.
type Overflow func(context.Context, io.Writer, Demand, func(Fallback) error) error

// Demand returns the age of a split queue on the elected submitting host.
// No evidence (including a slow or closed connection) means local policy only.
type Demand func(ctx context.Context, group string, minimum int, short bool) time.Duration

// One outstanding poll, on the existing reservation stream. The reader
// stops polls before the winning session can send its inventory.
type queueProbe struct {
	mu      sync.Mutex
	enc     *json.Encoder
	replies chan time.Duration
	active  bool
}

func (p *queueProbe) poll(ctx context.Context, group string, minimum int, short bool) time.Duration {
	p.mu.Lock()
	if p.enc == nil || ctx.Err() != nil {
		p.mu.Unlock()
		return 0
	}
	query := worker.PressureQuery{Group: group, Minimum: minimum, Short: short}
	err := p.enc.Encode(worker.Prepare{Pressure: &query})
	p.active = err == nil
	p.mu.Unlock()
	if err != nil {
		return 0
	}
	select {
	case d := <-p.replies:
		return d
	case <-ctx.Done():
	case <-time.After(500 * time.Millisecond):
		// Never use a delayed reply as the recheck under the provider gate.
		p.withdraw()
	}
	return 0
}

func (p *queueProbe) withdraw() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.enc != nil && p.active {
		_ = p.enc.Encode(worker.Prepare{Pressure: &worker.PressureQuery{}})
	}
	p.enc = nil
}

func (p *queueProbe) finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enc = nil
	close(p.replies)
}

type openCandidate func(context.Context, Fallback) (*session, error)

func (s *session) reserve(parent context.Context, fallback *Fallback, overflow Overflow, open openCandidate) (*session, string, func(), error) {
	ctx, stop := context.WithCancel(parent)
	saturated := make(chan *queueProbe, 1)
	wait := func() (*session, error) {
		if fallback == nil {
			saturated <- s.probe
			return s, s.waitForSlot()
		}
		return s.compete(ctx, stop, func() (*session, error) {
			next, err := open(ctx, *fallback)
			if err != nil {
				saturated <- s.probe
			} else if next.offer == worker.Busy {
				// Count each build on just one queue, even when the two
				// clients prefer opposite ends of the same builder pair.
				probe := s.probe
				if s.admission != nil && fallback.Name < s.admission.Builder {
					probe = next.probe
				}
				saturated <- probe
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
	var probe *queueProbe
	select {
	case r := <-permanent:
		return r.session, "", stop, r.err
	case probe = <-saturated:
	}
	// The competition may cancel its fallback context when the primary
	// wins. The provider has its own lifetime, including when it wins.
	cloudCtx, cancel := context.WithCancel(parent)
	offer := make(chan result)
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var demand Demand
		if probe != nil {
			demand = probe.poll
			defer probe.withdraw()
		}
		err := overflow(cloudCtx, s.Stderr, demand, func(f Fallback) error {
			c, err := open(cloudCtx, f)
			if err != nil {
				return err
			}
			if err := c.waitForSlot(); err != nil {
				return c.finish(err)
			}
			if f.Activate != nil {
				if err := f.Activate(); err != nil {
					c.failure(cloudCtx, "lease renewal")
					return c.finish(err)
				}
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
