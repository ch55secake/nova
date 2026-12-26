package remote

import (
	"context"
	"strings"
	"sync"

	"github.com/ch55secake/nova/internal/worker"
)

// Batch owns primary SSH workers for one CLI command. All calls share
// the command context and diagnostic stream. Close after dispatch drains.
type Batch struct {
	mu     sync.Mutex
	writes sync.Mutex
	idle   map[batchKey][]*session
}

type batchKey struct{ host, routes, platform string }

// Match the original registration and requirements, then restore the
// actual SSH route that won the platform probe. One in-flight job per SSH.
func (s *SSH) borrow() bool {
	s.key = batchKey{s.Host, strings.Join(s.Routes, "\x00"), s.Requirements.Platform}
	b := s.Batch
	b.mu.Lock()
	defer b.mu.Unlock()
	workers := b.idle[s.key]
	if len(workers) == 0 {
		return false
	}
	last := len(workers) - 1
	s.reuse = workers[last]
	workers[last] = nil
	b.idle[s.key] = workers[:last]
	s.Host, s.Routes = s.reuse.Host, nil
	return true
}

func (s *SSH) restoreRoutes() {
	s.Host = s.key.host
	if s.key.routes != "" {
		s.Routes = strings.Split(s.key.routes, "\x00")
	}
}

func (b *Batch) put(c *session) {
	// Retain only the transport, route and platform between jobs. A request
	// may reference an entire file inventory or a previous build's writers.
	host, key := c.Host, c.key
	c.SSH = SSH{Host: host}
	c.req = worker.Request{}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.idle == nil {
		b.idle = make(map[batchKey][]*session)
	}
	b.idle[key] = append(b.idle[key], c)
}

func (b *Batch) Close() {
	var wg sync.WaitGroup
	for _, list := range b.idle {
		for _, c := range list {
			wg.Go(func() { _ = c.finish(context.Canceled) })
		}
	}
	wg.Wait()
	b.idle = nil
}
