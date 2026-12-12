package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
