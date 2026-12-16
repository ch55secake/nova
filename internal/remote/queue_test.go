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
	for _, host := range []string{second, home + "-vm"} {
		if err := os.MkdirAll(filepath.Join(host, ".nova"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, ".nova/workers"), filepath.Join(host, ".nova/workers")); err != nil {
			t.Fatal(err)
		}
	}
	client.Stderr = io.Discard
	other := SSH{Host: "other", Stderr: io.Discard}
	for _, mode := range []string{"cloud", "permanent", "provider failure", "fallback idle"} {
		t.Run("overflow "+mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			log := filepath.Join(t.TempDir(), "ran")
			req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Source: workspace.Manifest{ID: strings.Repeat("a", 64), Dir: "."},
				Argv: []string{"sh", "-c", `echo "$HOME" >> "$1"; exit 23`, "_", log}}
			hold, err := client.start(ctx, d, req)
			if err != nil {
				t.Fatal(err)
			}
			unblock := func() { _ = hold.finish(context.Canceled) }
			if mode == "cloud" || mode == "fallback idle" {
				defer unblock()
			}
			if mode != "fallback idle" {
				busy, err := other.start(ctx, d, req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = busy.finish(context.Canceled) }()
			}
			primary, err := client.start(ctx, d, req)
			if err != nil || primary.offer != worker.Busy {
				t.Fatal("expected busy", err)
			}
			ended := make(chan struct{})
			overflow := func(ctx context.Context, _ io.Writer, take func(Fallback) error) error {
				defer close(ended)
				if mode == "cloud" {
					return take(Fallback{Name: "ephemeral:vm", Client: SSH{Host: "vm", Stderr: io.Discard}})
				}
				if mode == "fallback idle" {
					t.Error("idle fallback triggered provisioning")
					return nil
				}
				unblock()
				if mode == "provider failure" {
					return io.ErrUnexpectedEOF
				}
				<-ctx.Done()
				return ctx.Err()
			}
			chosen, name, release, err := primary.reserve(ctx, &Fallback{Name: "other", Client: other}, overflow, func(ctx context.Context, f Fallback) (*session, error) {
				return f.Client.start(ctx, d, req)
			})
			if err != nil {
				t.Fatal(err)
			}
			want := home
			if mode == "fallback idle" {
				want = second
			}
			if mode == "cloud" {
				want = home + "-vm"
				select {
				case <-ended:
					t.Fatal("provider released before execution")
				default:
				}
				if name != "ephemeral:vm" {
					t.Fatal(name)
				}
			}
			code, err := chosen.run(ctx, &build.Run{Started: time.Now(), Root: t.TempDir()}, Streams{io.Discard, io.Discard})
			release()
			if code != 23 || err != nil {
				t.Fatalf("command: %d %v", code, err)
			}
			if data, err := os.ReadFile(log); err != nil || string(data) != want+"\n" {
				t.Fatalf("expected one execution on %s: %s %v", want, data, err)
			}
		})
	}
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
