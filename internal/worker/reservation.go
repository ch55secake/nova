package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type reservation struct {
	slot, workspace *os.File
	replica, limit  int
}

func (r *reservation) release() {
	_ = r.workspace.Close()
	_ = r.slot.Close()
}

func reserve(ctx context.Context, slots, worktree string, maxJobs int, busy func() error) (*reservation, error) {
	for _, dir := range []string{slots, worktree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		limit := maxJobs
		if limit == 0 {
			limit = Measure().Jobs()
		}
		r, err := tryReserve(slots, worktree, limit)
		if err != nil || r != nil {
			return r, err
		}
		if busy != nil {
			if err := busy(); err != nil {
				return nil, err
			}
			busy = nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func tryReserve(slots, worktree string, limit int) (*reservation, error) {
	slot, _, err := firstFree(slots, limit)
	if err != nil || slot == nil {
		return nil, err
	}
	ok, err := withinLimit(slots, limit)
	if err != nil || !ok {
		_ = slot.Close()
		return nil, err
	}
	// Prefer the warm primary even when another worktree owns slot zero.
	tree, index, err := firstFree(worktree, limit)
	if err != nil || tree == nil {
		_ = slot.Close()
		return nil, err
	}
	return &reservation{slot, tree, index, limit}, nil
}

// A lower limit must count jobs still running in higher-numbered slots,
// even if slot zero is free. Claim our slot before counting so simultaneous
// admissions see each other. Normally there are no extra files to probe.
func withinLimit(dir string, limit int) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	if len(entries) <= limit {
		return true, nil
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		f, err := tryLock(filepath.Join(dir, entry.Name()))
		if err != nil {
			return false, err
		}
		if f == nil {
			limit--
			if limit < 0 {
				return false, nil
			}
		} else {
			_ = f.Close()
		}
	}
	return true, nil
}

func firstFree(dir string, count int) (*os.File, int, error) {
	for i := 0; i < count; i++ {
		f, err := tryLock(filepath.Join(dir, fmt.Sprintf("%d.lock", i)))
		if err != nil || f != nil {
			return f, i, err
		}
	}
	return nil, 0, nil
}

// File locks are released on worker exit, including crashes and disconnects.
func tryLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return f, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return nil, err
}
