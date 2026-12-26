package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func testBatch(t *testing.T, client SSH, d Deployment) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var pool Batch
	defer pool.Close()
	client.Batch = &pool
	var out, diag bytes.Buffer
	client.Stderr = &diag
	streams := Streams{&out, &diag}
	source := workspace.Manifest{ID: strings.Repeat("8", 64), Dir: "one"}
	job := func(s string) *build.Run {
		return &build.Run{Started: time.Now(), Root: t.TempDir(), Argv: []string{"sh", "-c", s}}
	}
	// The first deployment is the test's native binary. Subsequent jobs
	// exercise the public entry point even in checkouts without assets.
	first := job(`echo "$PPID"; exit 17`)
	req := worker.Request{Protocol: worker.Protocol, Argv: first.Argv, Source: source, MaxJobs: 1}
	client.borrow()
	if code, err := client.schedule(ctx, d, req, first, streams, nil); err != nil || code != 17 {
		t.Fatalf("first: %d %v %s", code, err, diag.String())
	}
	pid := strings.TrimSpace(out.String())
	out.Reset()
	if pid == "" {
		t.Fatal("missing worker PID")
	}
	other := client
	other.Batch = nil
	hold, err := other.start(ctx, d, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.waitForSlot(); err != nil {
		_ = hold.finish(err)
		t.Fatalf("idle worker retained slot: %v", err)
	}
	source.Dir = "two"
	second := job(`echo "$PPID ${PWD##*/}"; echo second >&2`)
	resume := client
	if !resume.borrow() {
		_ = hold.finish(context.Canceled)
		t.Fatal("no idle worker")
	}
	req.Argv, req.Source = second.Argv, source
	c, err := resume.start(ctx, d, req)
	_ = hold.finish(context.Canceled)
	if err != nil || c.offer != worker.Busy {
		t.Fatalf("skipped admission: %v %v", c, err)
	}
	if err := c.waitForSlot(); err != nil {
		t.Fatal(c.finish(err))
	}
	code, err := c.run(ctx, second, streams)
	if err != nil || code != 0 || out.String() != pid+" two\n" || diag.String() != "second\n" {
		t.Fatalf("second: %d %v %q %q", code, err, out.String(), diag.String())
	}
	client.Requirements.Tools = []string{"does-not-exist-in-batch"}
	if _, err := client.Run(ctx, job("echo unexpected"), source, nil, 1, streams, nil); !errors.Is(err, errUnavailable) {
		t.Fatalf("skipped requirements: %v", err)
	}
	client.Requirements.Tools = nil
	if code, err := client.schedule(ctx, d, req, job(""), streams, nil); err != nil || code != 0 {
		t.Fatalf("reopen: %d %v", code, err)
	}
	child, stop := context.WithCancel(ctx)
	defer stop()
	w := &cancelWriter{cancel: stop}
	_, err = client.Run(child, job("sleep 30 & echo ready; wait"), source, nil, 1, Streams{w, &diag}, nil)
	if !errors.Is(err, context.Canceled) || w.String() != "ready\n" {
		t.Fatalf("cancel reused worker: %v %q", err, w.String())
	}
}

func BenchmarkBatchWorkers(b *testing.B) {
	for _, batch := range []bool{false, true} {
		b.Run(fmt.Sprintf("persistent=%t", batch), func(b *testing.B) {
			client := localSSH(b)
			source := workspace.Manifest{ID: strings.Repeat("7", 64), Dir: "."}
			if _, err := client.Deploy(b.Context()); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				var pool Batch
				if batch {
					client.Batch = &pool
				}
				for range 10 {
					r := &build.Run{Started: time.Now(), Argv: []string{"true"}}
					if code, err := client.Run(b.Context(), r, source, nil, 1, Streams{io.Discard, io.Discard}, nil); err != nil || code != 0 {
						b.Fatalf("status: %d, %v", code, err)
					}
				}
				pool.Close()
			}
		})
	}
}
