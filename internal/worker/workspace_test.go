package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/workspace"
)

func TestWorkspaceHeldThroughRetrieval(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	in, control := io.Pipe()
	out, events := io.Pipe()
	defer func() { _ = control.Close() }()
	defer func() { _ = out.Close() }()
	done := make(chan error, 1)
	go func() {
		err := Serve(ctx, in, events)
		_ = events.CloseWithError(err)
		done <- err
	}()
	req := Request{
		Protocol: Protocol, MaxJobs: 1, Source: workspace.Manifest{ID: strings.Repeat("d", 64), Dir: "."},
		Argv: []string{"touch", "output"}, Artifacts: []string{"output"},
	}
	send, recv := json.NewEncoder(control), json.NewDecoder(out)
	if err := send.Encode(req); err != nil {
		t.Fatal(err)
	}
	if err := recv.Decode(&Ready{}); err != nil {
		t.Fatal(err)
	}
	if err := send.Encode(Start{Synced: true}); err != nil {
		t.Fatal(err)
	}
	var event Event
	if err := recv.Decode(&event); err != nil || event.Type != "exit" || event.Code != 0 {
		t.Fatalf("exit: %+v, %v", event, err)
	}
	dir := filepath.Dir(filepath.Join(home, req.Source.Path()))
	queued, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	if _, err := acquire(queued, dir, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("workspace available during retrieval: %v", err)
	}
	_ = control.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
}

func TestReservationCapacity(t *testing.T) {
	dir := t.TempDir()
	first, err := acquire(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := acquire(t.Context(), dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, err := acquire(ctx, dir, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected queued reservation to time out, got %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	next, err := acquire(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = next.Close()
}

func TestReconcileConfinesStaleFiles(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "src")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(root, []string{"nested/input"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(root, "nested")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "input")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(root, nil); err == nil {
		t.Fatal("followed a symlink out of the workspace")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}
}
