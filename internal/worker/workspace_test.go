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
	var offer SlotOffer
	if err := recv.Decode(&offer); err != nil || offer.Status != Reserved {
		t.Fatalf("reservation: %+v, %v", offer, err)
	}
	if err := send.Encode(Prepare{}); err != nil {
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
	slots := filepath.Join(home, ".nova", "slots")
	for _, path := range []string{dir, slots} {
		if f, _, err := firstFree(path, 1); err != nil || f != nil {
			t.Fatalf("%s reservation lost during retrieval: %v", path, err)
		}
	}
	_ = control.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	lock, err := reserve(ctx, slots, dir, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	lock.release()
}

func TestReservationCapacity(t *testing.T) {
	slots, dir, other := t.TempDir(), t.TempDir(), t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := reserve(ctx, slots, dir, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := reserve(ctx, slots, dir, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.replica != 0 || second.replica != 1 || first.limit < 1 {
		t.Fatalf("reservations: %+v, %+v", first, second)
	}
	queued, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	var notices int
	if _, err := reserve(queued, slots, other, 2, func(QueueInfo) error {
		notices++
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) || notices != 1 {
		t.Fatalf("expected queued reservation to time out, got %v", err)
	}
	first.release()
	// A drop to one job under memory pressure must still count busy slot 1.
	busy := errors.New("busy")
	if r, err := reserve(ctx, slots, other, 1, func(QueueInfo) error { return busy }); !errors.Is(err, busy) || r != nil {
		t.Fatalf("admitted another job after shrinking: %+v, %v", r, err)
	}
	next, err := reserve(ctx, slots, other, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.replica != 0 {
		t.Fatalf("unused worktree skipped its primary: %+v", next)
	}
	next.release()
	second.release()
	reused, err := reserve(ctx, slots, dir, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reused.release()
	if reused.replica != 0 {
		t.Fatal("did not return to the warm primary")
	}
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
