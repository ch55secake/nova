package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func exportWakePath(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nova")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "export-repo.fifo")
}

func TestExportWakeAfterFailure(t *testing.T) {
	path := exportWakePath(t)
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if wakeExport("repo") {
		t.Fatal("stale pipe suppressed worker launch")
	}

	// A blocking test writer synchronizes with the reader without sleeps.
	// The foreground wake itself must work through a separate nonblocking fd.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	woke := make(chan bool, 1)
	go func() {
		writer, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			woke <- false
			return
		}
		defer func() { _ = writer.Close() }()
		woke <- !wakeExport("other") && wakeExport("repo")
	}()
	attempts := 0
	err := drainExports(ctx, "repo", func() error {
		attempts++
		if wakeExport("repo") {
			t.Fatal("accepted a wake during an upload")
		}
		if attempts == 1 {
			return errors.New("offline")
		}
		cancel()
		return nil
	})
	if err != nil || attempts != 2 || !<-woke {
		t.Fatalf("expected a retry on the next wake, got %d attempts: %v", attempts, err)
	}
	if wakeExport("repo") {
		t.Fatal("exited worker still accepting wakes")
	}
}

func TestExportWakeTimeout(t *testing.T) {
	exportWakePath(t)
	if waitForExport(t.Context(), "repo", time.Now()) {
		t.Fatal("timeout triggered an upload")
	}
	// Simulate a write delivered just as the idle deadline expires.
	fd, gate, err := exportPipe("repo", true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	defer func() { _ = unix.Close(fd) }()
	if !wakeExport("repo") || !waitForExport(t.Context(), "repo", time.Now()) {
		t.Fatal("lost wake at deadline")
	}
	if err := unix.Flock(int(gate.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if wakeExport("repo") {
		t.Fatal("retiring worker suppressed fallback")
	}
}

func TestExportWakeUnavailable(t *testing.T) {
	path := exportWakePath(t)
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if wakeExport("repo") {
		t.Fatal("wrote to a regular file")
	}
	offline := errors.New("offline")
	attempts := 0
	err := drainExports(t.Context(), "repo", func() error {
		attempts++
		return offline
	})
	if attempts != 1 || !errors.Is(err, offline) {
		t.Fatalf("expected one immediate attempt, got %d: %v", attempts, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "existing" {
		t.Fatalf("unexpected pipe contents: %q, %v", data, err)
	}
}
