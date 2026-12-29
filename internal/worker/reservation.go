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

func reserve(ctx context.Context, slots, worktree string, maxJobs int, busy func(QueueInfo) error) (*reservation, error) {
	return reserveRequest(ctx, slots, queueRequest{Worktree: worktree, MaxJobs: maxJobs}, busy, pressureStream{})
}

type pressureStream struct {
	queries <-chan PressureQuery
	reply   func(time.Duration) error
}

func reserveRequest(ctx context.Context, slots string, request queueRequest, busy func(QueueInfo) error, stream pressureStream) (*reservation, error) {
	for _, dir := range []string{slots, request.Worktree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	gate, err := os.Open(slots)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gate.Close() }()
	q := waiter{queueRequest: request}
	defer q.leave()
	var pending *PressureQuery
	lastAhead, moved := -1, time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The directory lock covers just one admission decision. Never
		// hold it while notifying the client, waiting or running a build.
		delay := time.Millisecond
		err := syscall.Flock(int(gate.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			r, info, err := q.turn(slots)
			if err != nil || r != nil {
				return r, err
			}
			var sustained time.Duration
			if pending != nil {
				sustained, err = q.pressure(slots, *pending, time.Now())
				if err != nil {
					return nil, err
				}
			}
			if err := syscall.Flock(int(gate.Fd()), syscall.LOCK_UN); err != nil {
				return nil, err
			}
			if busy != nil {
				if err := busy(info); err != nil {
					return nil, err
				}
				busy = nil
			}
			if pending != nil {
				if err := stream.reply(sustained); err != nil {
					return nil, err
				}
				pending = nil
			}
			// The front waiter from each host needs to notice a release
			// promptly, even behind a long burst from a different host.
			depth := min(info.Ahead, q.depth)
			if lastAhead != info.Ahead {
				lastAhead, moved = info.Ahead, time.Now()
			}
			delay = 100 * time.Millisecond
			if time.Since(moved) < time.Second {
				delay = min(delay, time.Duration(10+5*depth)*time.Millisecond)
			} else if depth == 0 {
				delay = 25 * time.Millisecond
			}
		} else if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case query := <-stream.queries:
			pending = &query
		case <-time.After(delay):
		}
	}
}

// Count other jobs, including those still running in higher-numbered slots
// after the limit fell. The provisional slot is already locked so older
// versions of the worker also see it when checking their own limit.
func occupied(dir string, entries []os.DirEntry, slot *os.File) (int, error) {
	used := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".lock") || (slot != nil && entry.Name() == filepath.Base(slot.Name())) {
			continue
		}
		f, err := tryLock(filepath.Join(dir, entry.Name()))
		if err != nil {
			return 0, err
		}
		if f == nil {
			used++
		} else {
			_ = f.Close()
		}
	}
	return used, nil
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
