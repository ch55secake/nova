package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

// Exercise both ends of the wire with the host's native worker. Tests also
// run in clean checkouts before any cross-compiled assets have been built.
func TestExecution(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "nova-worker")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/nova-worker").CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v: %s", err, out)
	}
	client := localSSH(t)
	d := Deployment{Digest: "test"}
	dir := filepath.Join(os.Getenv("HOME"), ".nova", "workers", d.Digest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binary, filepath.Join(dir, "nova-worker")); err != nil {
		t.Fatal(err)
	}

	t.Run("profile side channel", func(t *testing.T) {
		for _, data := range []string{`[{"id":1,"stage":"test","duration_ns":1,"after":[]}]`, `[{"secret":"sensitive"}]`, ""} {
			var stdout, stderr, diag bytes.Buffer
			client := client
			client.Stderr = &diag
			req := worker.Request{Protocol: worker.Protocol, Profile: true, MaxJobs: 1,
				Source: workspace.Manifest{ID: strings.Repeat("a", 64), Dir: "."},
				Argv:   []string{"sh", "-c", `printf '%s' "$1" > "$NOVA_PROFILE"; printf out; printf err >&2; exit 7`, "_", data}}
			r := &build.Run{Profile: true, Started: time.Now(), Root: t.TempDir()}
			code, err := client.schedule(t.Context(), d, req, r, Streams{&stdout, &stderr}, nil)
			invalid := strings.Contains(data, "secret")
			if err != nil || code != 7 || stdout.String() != "out" || stderr.String() != "err" || strings.Contains(diag.String(), "secret") || strings.Contains(diag.String(), "sensitive") || strings.Contains(diag.String(), "invalid timing") != invalid || (len(r.Spans) == 1) != (data != "" && !invalid) {
				t.Fatalf("code %d err %v streams %q %q diagnostics %q spans %+v", code, err, stdout.String(), stderr.String(), diag.String(), r.Spans)
			}
		}
	})

	t.Run("binary output and status", func(t *testing.T) {
		client := client
		var stdout, stderr bytes.Buffer
		client.Stderr = &stderr
		req := worker.Request{
			Protocol: worker.Protocol,
			Argv: []string{"sh", "-c", `printf '%s\n' "$PWD" "$@"; printf '\000\377' >&2; exit 255`,
				"_", "two words", "", "$(uname)", "--help"},
			Source:  workspace.Manifest{ID: strings.Repeat("a", 64), Dir: "apps/cli"},
			MaxJobs: 1,
		}
		run := &build.Run{Started: time.Now(), Root: t.TempDir()}
		code, err := client.schedule(t.Context(), d, req, run, Streams{&stdout, &stderr}, nil)
		if err != nil || code != 255 {
			t.Fatalf("status: %d, %v; stderr: %q", code, err, stderr.Bytes())
		}
		if !strings.HasSuffix(stdout.String(), "/apps/cli\ntwo words\n\n$(uname)\n--help\n") || stderr.String() != "\x00\xff" {
			t.Fatalf("stdout: %q, stderr: %q", stdout.Bytes(), stderr.Bytes())
		}
		if run.ExitCode == nil || *run.ExitCode != 255 || run.Execution <= 0 || run.Sync <= 0 || run.Queue <= 0 {
			t.Fatalf("missing command measurements: %+v", run)
		}
		if !strings.HasPrefix(stdout.String(), run.RemoteRoot+"/apps/cli\n") {
			t.Fatalf("remote root %q does not match command directory: %q", run.RemoteRoot, stdout.String())
		}
	})

	t.Run("low disk declines before sync", func(t *testing.T) {
		host := client
		host.Storage.FreeGiB = 1 << 32
		req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Argv: []string{"true"}, Source: workspace.Manifest{ID: strings.Repeat("f", 64), Dir: "."}}
		if _, err := host.start(t.Context(), d, req); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), "GiB free") {
			t.Fatalf("low disk: %v", err)
		}
	})
	t.Run("startup diagnostics", func(t *testing.T) {
		client := client
		var diagnostics, workload bytes.Buffer
		client.Stderr = &diagnostics
		req := worker.Request{
			Protocol: worker.Protocol, MaxJobs: 1,
			Source: workspace.Manifest{ID: strings.Repeat("b", 64), Dir: "."},
		}
		for _, tc := range []struct {
			executable string
			wantHelp   bool
		}{{"./does-not-exist", false}, {"nova-test-missing-program", true}} {
			diagnostics.Reset()
			req.Argv = []string{tc.executable}
			r := &build.Run{Started: time.Now(), Root: t.TempDir()}
			code, err := client.schedule(t.Context(), d, req, r, Streams{&workload, &workload}, nil)
			if err != nil || code != 127 || workload.Len() != 0 || !strings.Contains(diagnostics.String(), "start command") ||
				!strings.Contains(diagnostics.String(), tc.executable) || strings.Contains(diagnostics.String(), "nova --help") != tc.wantHelp {
				t.Fatalf("exit %d, %v, output %q, diagnostics %q", code, err, workload.String(), diagnostics.String())
			}
		}
	})

	t.Run("stream then cancel", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req := worker.Request{
			Protocol: worker.Protocol,
			Argv:     []string{"sh", "-c", `sleep 30 & echo ready; wait`},
			Source:   workspace.Manifest{ID: strings.Repeat("b", 64), Dir: "."},
			MaxJobs:  1,
		}
		// The worker cannot finish before the client reads the first chunk.
		out := &cancelWriter{cancel: cancel}
		run := &build.Run{Started: time.Now(), Root: t.TempDir()}
		_, err := client.schedule(ctx, d, req, run, Streams{out, client.Stderr}, nil)
		if !errors.Is(err, context.Canceled) || out.String() != "ready\n" {
			t.Fatalf("output %q, error %v", out.String(), err)
		}
		run.Finish(ctx, err, errors.Is(err, ErrInterrupted))
		if run.Status != "cancelled" || run.FailedPhase != build.Running || run.ExitCode == nil || *run.ExitCode != 130 {
			t.Fatalf("cancellation: %+v", run)
		}
	})

	t.Run("working tree", func(t *testing.T) {
		client := client
		client.SSHConfig = filepath.Join(t.TempDir(), "lease config")
		t.Setenv("NOVA_TEST_SSH_CONFIG", client.SSHConfig)
		if _, err := client.Detect(t.Context()); err != nil {
			t.Fatal(err)
		}
		testWorkingTree(t, client, d)
	})
	t.Run("incremental sources", func(t *testing.T) {
		testIncrementalSources(t, client, d)
	})
	t.Run("graph snapshots", func(t *testing.T) {
		testGraphSnapshots(t, client, d)
	})
	t.Run("overlapping builds", func(t *testing.T) {
		testOverlappingBuilds(t, client, d)
	})
	t.Run("persistent workers", func(t *testing.T) {
		testBatch(t, client, d)
	})
	t.Run("first available builder", func(t *testing.T) {
		testQueue(t, client, d)
	})
	t.Run("artifacts", func(t *testing.T) {
		testArtifacts(t, client, d)
	})
}

func TestLostSession(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
read -r request
echo '{"status":"reserved"}'
read -r inventory
echo '{"need_git":false,"max_jobs":1}'
read -r start
exit 255
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	client := SSH{Host: "test", Stderr: io.Discard}
	run := &build.Run{Started: time.Now(), Root: t.TempDir()}
	_, err := client.schedule(t.Context(), Deployment{}, worker.Request{}, run, Streams{io.Discard, io.Discard}, nil)
	run.Finish(t.Context(), err, errors.Is(err, ErrInterrupted))
	if run.Status != "interrupted" || run.FailedPhase != build.Running || run.ExitCode != nil {
		t.Fatalf("lost session: %+v, %v", run, err)
	}
}

type cancelWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelWriter) Write(p []byte) (int, error) {
	w.cancel()
	return w.Buffer.Write(p)
}

func TestMissingExitStatus(t *testing.T) {
	for _, input := range []string{`{"type":"stdout","data":"YWJj"}`, `{"type":"other"}`, `{"type":"exit","code":-1}`} {
		if _, err := receive(json.NewDecoder(strings.NewReader(input)), Streams{io.Discard, io.Discard}, io.Discard, &build.Run{}); err == nil {
			t.Errorf("accepted invalid response %q", input)
		}
	}
}
