package remote

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ch55secake/nova/internal/worker"
)

// Select by the live platform. Only embedded asset digests, fixed platform
// names and validated PATH tool names may enter the remote shell.
func connectScript(s SSH) string {
	if ValidateRequirements(s.Requirements) != nil {
		return ""
	}
	var script strings.Builder
	script.WriteString("case \"$(uname -sm)\" in\n")
	for system, platform := range platforms {
		if s.Requirements.Platform != "" && s.Requirements.Platform != platform {
			continue
		}
		data, err := assets.ReadFile("assets/nova-worker-" + strings.ReplaceAll(platform, "/", "-"))
		if err != nil {
			continue
		}
		_, _ = fmt.Fprintf(&script, "'%s') digest=%x;;\n", system, sha256.Sum256(data))
	}
	script.WriteString("*) exit 42;;\nesac\n" + setup)
	for _, tool := range s.Requirements.Tools {
		script.WriteString("command -v " + tool + " >/dev/null || exit 42\n")
	}
	script.WriteString(`[ -x "$worker" ] && verify "$worker" || exit 42
exec "$worker" connect`)
	return script.String()
}

// Warm overlaps inventory with a read-only greeting. Nothing is enqueued
// and no request or paths are sent before the local scan succeeds. On a
// miss Run takes the ordinary installation and fallback paths.
func (s *SSH) Warm(ctx context.Context, scan func() error) error {
	if s.SSHConfig != "" || s.Batch != nil {
		return scan()
	}
	pending := make(chan *session, 1)
	probe := *s
	probe.key = batchKey{s.Host, strings.Join(s.Routes, "\x00"), s.Requirements.Platform}
	ctx, stop := context.WithCancel(ctx)
	go func() { pending <- probe.greet(ctx) }()
	if err := scan(); err != nil {
		stop()
		if c := <-pending; c != nil {
			_ = c.finish(err)
		}
		return err
	}
	c := <-pending
	if c == nil {
		stop()
	} else {
		cancel := c.cancel
		c.cancel = func() { cancel(); stop() }
		s.Host, s.Routes, s.key, s.reuse = c.Host, nil, c.key, c
	}
	return nil
}

func (s SSH) greet(ctx context.Context) *session {
	script := connectScript(s)
	if script == "" {
		return nil
	}
	mu := new(sync.Mutex)
	s.Stderr = lockedWriter{mu, s.Stderr}
	if len(s.Routes) > 0 {
		probe, stop := context.WithTimeout(ctx, time.Minute)
		_, err := s.Detect(probe)
		stop()
		if err != nil {
			return nil
		}
	}
	c, err := s.openStream(ctx, script)
	if err != nil {
		return nil
	}
	timer := time.AfterFunc(time.Minute, c.cancel)
	var hello worker.Hello
	err = c.dec.Decode(&hello)
	if !timer.Stop() || err != nil || hello.Protocol != worker.Protocol ||
		hello.Platform != "darwin/arm64" && hello.Platform != "linux/amd64" ||
		s.Requirements.Platform != "" && hello.Platform != s.Requirements.Platform {
		_ = c.finish(context.Canceled)
		return nil
	}
	c.platform, c.writes = hello.Platform, mu
	return c
}
