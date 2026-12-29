package remote

import (
	"bytes"
	"context"
	"fmt"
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

func startSession(t *testing.T, ctx context.Context, host SSH, d Deployment, req worker.Request, want worker.Offer) *session {
	t.Helper()
	s, err := host.start(ctx, d, req)
	if err != nil || s.offer != want {
		t.Fatalf("expected %s from %s: %v, %v", want, host.Host, s, err)
	}
	return s
}

func releaseSession(s *session) func() {
	return func() {
		if s != nil {
			_ = s.finish(context.Canceled)
			s = nil
		}
	}
}

func testGoFixture(t *testing.T, path, pkg string) {
	t.Helper()
	var src strings.Builder
	src.WriteString("package " + pkg + "\n")
	for i := range 1500 {
		fmt.Fprintf(&src, "func F%d(x int) int { return x+%d }\n", i, i)
	}
	if err := os.WriteFile(path, []byte(src.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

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
	t.Run("shared results", func(t *testing.T) { testSharedResults(t, client, other, d) })
	t.Run("workspace affinity", func(t *testing.T) { testAffinity(t, client, other, d) })
	t.Run("split pressure", func(t *testing.T) { testSplitPressure(t, client, other, d) })
	t.Run("Boat Nix failure", func(t *testing.T) { testBoatNixFailure(t, client, d) })
	t.Run("withdraw and recover", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Argv: []string{"true"},
			Source: workspace.Manifest{ID: strings.Repeat("c", 64), Dir: "."}}
		hold := startSession(t, ctx, client, d, req, worker.Reserved)
		dead := startSession(t, ctx, client, d, req, worker.Busy)
		withdrawn := startSession(t, ctx, client, d, req, worker.Busy)
		_ = withdrawn.finish(context.Canceled)
		if err := dead.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = dead.finish(context.Canceled)
		// EOF removes a ticket immediately; SIGKILL leaves an unlocked
		// ticket behind for the next worker to discover and remove.
		tickets := filepath.Join(home, ".nova", "slots", "wait-*")
		if paths, err := filepath.Glob(tickets); err != nil || len(paths) != 1 {
			t.Fatalf("expected one abandoned ticket: %v, %v", paths, err)
		}
		host := client
		host.Overflow = func(context.Context, io.Writer, Demand, func(Fallback) error) error {
			_ = hold.finish(context.Canceled)
			return nil
		}
		alt := other
		alt.Requirements.Tools = []string{"missing-nova-test-command"}
		run := &build.Run{Builder: "primary", Started: time.Now(), Root: t.TempDir()}
		code, err := host.schedule(ctx, d, req, run, Streams{io.Discard, io.Discard}, &Fallback{Name: "alternate", Client: alt})
		if err != nil || code != 0 || run.Builder != "primary" {
			t.Fatalf("next job: %d, %v, %s", code, err, run.Builder)
		}
		want := build.Admission{Builder: "primary", Status: "reserved", Limit: 1, Used: 1, Reason: "capacity"}
		if len(run.Admissions) != 2 || run.Admissions[0] != want || run.Admissions[1] != (build.Admission{Builder: "alternate", Status: "unavailable", Failure: "required tools"}) {
			t.Fatalf("unexpected admission records: %+v", run.Admissions)
		}
		if paths, err := filepath.Glob(tickets); err != nil || len(paths) != 0 {
			t.Fatalf("tickets after recovery: %v, %v", paths, err)
		}
	})
	for _, mode := range []string{"cloud", "permanent", "provider failure", "renewal failure", "fallback idle"} {
		t.Run("overflow "+mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			log := filepath.Join(t.TempDir(), "ran")
			req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Source: workspace.Manifest{ID: strings.Repeat("a", 64), Dir: "."},
				Argv: []string{"sh", "-c", `echo "$HOME" >> "$1"; exit 23`, "_", log}}
			hold := startSession(t, ctx, client, d, req, worker.Reserved)
			unblock := releaseSession(hold)
			if mode == "cloud" || mode == "fallback idle" {
				defer unblock()
			}
			if mode != "fallback idle" {
				otherHold := startSession(t, ctx, other, d, req, worker.Reserved)
				defer releaseSession(otherHold)()
			}
			primary := startSession(t, ctx, client, d, req, worker.Busy)
			ended := make(chan struct{})
			overflow := func(ctx context.Context, _ io.Writer, _ Demand, take func(Fallback) error) error {
				defer close(ended)
				if mode == "cloud" || mode == "renewal failure" {
					vm := Fallback{Name: "ephemeral:vm", Client: SSH{Host: "vm", Stderr: io.Discard}}
					if mode == "renewal failure" {
						defer unblock()
						vm.Activate = func() error { return io.ErrUnexpectedEOF }
					}
					return take(vm)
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
			for _, dir := range []string{home, second} {
				if paths, err := filepath.Glob(filepath.Join(dir, ".nova", "slots", "wait-*")); err != nil || len(paths) != 0 {
					t.Fatalf("tickets after %s win: %v, %v", mode, paths, err)
				}
			}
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
			releasePrimary := releaseSession(startSession(t, ctx, client, d, req, worker.Reserved))
			t.Cleanup(releasePrimary)
			var releaseOther func()
			if tc.busy {
				releaseOther = releaseSession(startSession(t, ctx, other, d, req, worker.Reserved))
				t.Cleanup(releaseOther)
			}
			p := startSession(t, ctx, client, d, req, worker.Busy)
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

// Two independent callers prefer opposite ends of a saturated pair. The
// first can spill to the VM, the second must keep its permanent ticket.
func testSplitPressure(t *testing.T, a, b SSH, d Deployment) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Argv: []string{"true"},
		Source: workspace.Manifest{ID: strings.Repeat("f", 64), Dir: "."}}
	one := startSession(t, ctx, a, d, req, worker.Reserved)
	two := startSession(t, ctx, b, d, req, worker.Reserved)
	defer releaseSession(two)()
	enrolled := make(chan struct{})
	second := make(chan struct{})
	run := func(origin string, primary, alternate SSH, name, fallback string) <-chan error {
		t.Helper()
		job := req
		job.Origin = origin
		job.Argv = []string{"sh", "-c", `printf '%s' "$HOME"; exit 23`}
		primary.admission = &build.Admission{Builder: name}
		s := startSession(t, ctx, primary, d, job, worker.Busy)
		if origin == "second" && primary.admission.OtherHosts != 1 {
			t.Fatalf("cross-host contention missing: %+v", primary.admission)
		}
		overflow := func(ctx context.Context, _ io.Writer, demand Demand, take func(Fallback) error) error {
			if demand == nil || demand(ctx, "fleet", 2, false) != 0 {
				t.Error("unexpected initial shared trigger")
				return nil
			}
			if origin == "second" {
				close(second)
				<-ctx.Done()
				return ctx.Err()
			}
			close(enrolled)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-second:
			}
			if demand(ctx, "fleet", 2, false) <= 0 {
				t.Error("split demand missing")
				return nil
			}
			return take(Fallback{Name: "ephemeral:test", Client: SSH{Host: "vm", Stderr: io.Discard}})
		}
		done := make(chan error, 1)
		root := t.TempDir()
		go func() {
			winner, cloud, release, err := s.reserve(ctx, &Fallback{Name: fallback, Client: alternate}, overflow, func(ctx context.Context, f Fallback) (*session, error) {
				return f.Client.start(ctx, d, job)
			})
			defer release()
			if err != nil {
				done <- winner.finish(err)
				return
			}
			want := os.Getenv("HOME")
			if origin == "first" {
				want += "-vm"
			}
			var out bytes.Buffer
			code, err := winner.run(ctx, &build.Run{Started: time.Now(), Root: root}, Streams{&out, io.Discard})
			if err != nil || code != 23 || out.String() != want || (cloud != "") != (origin == "first") {
				err = fmt.Errorf("%s: host=%s, cloud=%s, code=%d, err=%v", origin, out.String(), cloud, code, err)
			}
			done <- err
		}()
		return done
	}
	first := run("first", b, a, "b", "a")
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-enrolled:
	}
	next := run("second", a, b, "a", "b")
	if err := <-first; err != nil {
		t.Error(err)
	}
	_ = one.finish(context.Canceled)
	if err := <-next; err != nil {
		t.Fatal(err)
	}
}

// Compare the same incremental command under the normal race and bounded
// waiting. Both hosts really compile a missing dependency, in isolated roots.
func testAffinity(t *testing.T, client, other SSH, d Deployment) {
	dir := t.TempDir()
	testGoFixture(t, filepath.Join(dir, "dep.go"), "dep")
	for i, mode := range []string{"first available", "warm", "timeout", "evicted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, TrackWorkspace: true, Tools: []string{"go"},
				Source: workspace.Manifest{ID: strings.Repeat(string("1234"[i]), 64), Dir: ".", Files: []string{"dep.go"}},
				Argv:   []string{"sh", "-ec", `if ! test -f dep.o; then go tool compile -o dep.o dep.go; echo compiled; fi; echo done`}}
			var stdout, stderr bytes.Buffer
			streams := Streams{&stdout, &stderr}
			warm := &build.Run{Started: time.Now(), Root: dir}
			if code, err := client.schedule(ctx, d, req, warm, streams, nil); err != nil || code != 0 || !warm.ColdWorkspace || warm.Hint.Generation == "" {
				t.Fatalf("seed: %d %v %s", code, err, stderr.String())
			}
			stdout.Reset()
			hold := startSession(t, ctx, client, d, req, worker.Reserved)
			release := releaseSession(hold)
			defer release()
			start := time.Now()
			p, err := client.start(ctx, d, req)
			if err != nil || p.offer != worker.Busy || p.hint != warm.Hint {
				t.Fatalf("busy hint: %v %v", p, err)
			}
			p.Affinity = func(_ context.Context, _ string, primary build.WorkspaceHint, _ string, alt build.WorkspaceHint) *build.Affinity {
				if primary != warm.Hint || alt.Generation != "" {
					t.Errorf("unexpected hints: %+v %+v", primary, alt)
				}
				if mode == "timeout" {
					return &build.Affinity{Limit: 10 * time.Millisecond}
				}
				if mode == "evicted" {
					if err := os.Remove(filepath.Join(filepath.Dir(warm.RemoteRoot), "generation")); err != nil {
						t.Error(err)
					}
				}
				release()
				if mode == "first available" {
					return nil
				}
				return &build.Affinity{Limit: 2 * time.Second}
			}
			altCtx, stop := context.WithCancel(ctx)
			defer stop()
			winner, err := p.compete(altCtx, stop, func() (*session, error) { return other.start(altCtx, d, req) })
			if err != nil {
				t.Fatal(err)
			}
			run := &build.Run{Started: start, Root: dir}
			code, err := winner.run(ctx, run, streams)
			want := "compiled\ndone\n"
			if mode == "warm" {
				want = "done\n"
			}
			if err != nil || code != 0 || stdout.String() != want {
				t.Fatalf("execution %d %v %q %s", code, err, stdout.String(), stderr.String())
			}
			t.Logf("incremental wall %s, duplicate compiles %d", time.Since(start), strings.Count(stdout.String(), "compiled"))
		})
	}
}
