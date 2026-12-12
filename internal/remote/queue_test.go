package remote

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func testQueue(t *testing.T, client SSH, d Deployment) {
	home := os.Getenv("HOME")
	second := home + "-other"
	if err := os.MkdirAll(filepath.Join(second, ".nova"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".nova/workers"), filepath.Join(second, ".nova/workers")); err != nil {
		t.Fatal(err)
	}
	client.Stderr = io.Discard
	other := SSH{Host: "other", Stderr: io.Discard}
	for _, tc := range []struct {
		name, want    string
		busy, missing bool
	}{
		{name: "fallback idle", want: second},
		{name: "fallback frees first", want: second, busy: true},
		{name: "primary frees first", want: home, busy: true},
		{name: "missing tool", want: home, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			log := filepath.Join(t.TempDir(), "ran")
			req := worker.Request{
				Protocol: worker.Protocol, MaxJobs: 1,
				Source: workspace.Manifest{ID: strings.Repeat("e", 64), Dir: "."},
				Argv:   []string{"sh", "-c", `echo "$HOME" >> "$1"; exit 43`, "_", log},
			}
			hold := func(host SSH) func() {
				t.Helper()
				s, err := host.start(ctx, d, req)
				if err != nil || s.offer != worker.Reserved {
					t.Fatalf("hold %s: %v", host.Host, err)
				}
				release := func() {
					if s != nil {
						_ = s.finish(context.Canceled)
						s = nil
					}
				}
				t.Cleanup(release)
				return release
			}
			releasePrimary := hold(client)
			var releaseOther func()
			if tc.busy {
				releaseOther = hold(other)
			}
			p, err := client.start(ctx, d, req)
			if err != nil || p.offer != worker.Busy {
				t.Fatalf("expected primary to be busy: %v", err)
			}
			altCtx, stop := context.WithCancel(ctx)
			defer stop()
			winner, err := p.compete(altCtx, stop, func() (*session, error) {
				req.Fallback = true
				if tc.missing {
					req.Argv = []string{"missing-nova-test-command"}
				}
				next, err := other.start(altCtx, d, req)
				if tc.want == home {
					releasePrimary()
				} else if releaseOther != nil {
					releaseOther()
				}
				return next, err
			})
			if err != nil {
				t.Fatal(err)
			}
			run := &build.Run{Root: t.TempDir(), Started: time.Now()}
			code, err := winner.run(ctx, run, Streams{io.Discard, io.Discard})
			if code != 43 || err != nil {
				t.Fatalf("command: %d, %v", code, err)
			}
			if data, err := os.ReadFile(log); err != nil || string(data) != tc.want+"\n" {
				t.Fatalf("expected exactly one execution on %s, got %q: %v", tc.want, data, err)
			}
		})
	}
}
