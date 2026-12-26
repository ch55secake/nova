package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

type queueRequest struct {
	Worktree string
	MaxJobs  int
	Light    bool
}

func (r queueRequest) limit(auto func() Capacity) int {
	if r.MaxJobs == 0 {
		return auto().admissionLimit(r.Light)
	}
	return r.MaxJobs
}

func (r queueRequest) replicas(auto func() Capacity, used int) int {
	if r.MaxJobs == 0 && r.Light && used >= auto().Jobs() {
		return 1
	}
	return r.limit(auto)
}

type waiter struct {
	queueRequest
	ticket *os.File
}

func (q *waiter) leave() {
	if q.ticket != nil {
		_ = os.Remove(q.ticket.Name())
		_ = q.ticket.Close()
		q.ticket = nil
	}
}

// The slots directory is locked while allocating the next sequence number.
// Only contended requests leave a ticket, and numbering can restart whenever
// the queue drains. The ticket's lock, not a PID or timeout, proves liveness.
func (q *waiter) join(slots string, last uint64) error {
	name := filepath.Join(slots, fmt.Sprintf("wait-%020d", last+1))
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	q.ticket = f
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	return json.NewEncoder(f).Encode(q.queueRequest)
}

func earlierRequest(path string) (*queueRequest, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil // cancellation or a fallback win during the scan
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		// A worker died, possibly before it finished writing the ticket.
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return nil, nil
	} else if !errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, err
	}
	var req queueRequest
	if err := json.NewDecoder(f).Decode(&req); err != nil {
		return nil, err
	}
	return &req, nil
}

// turn runs under the slots directory lock. Use the same occupancy and
// automatic limit for every candidate in a single admission decision.
func (q *waiter) turn(slots string) (r *reservation, info QueueInfo, err error) {
	return q.admit(slots, sync.OnceValue(Measure))
}

func (q *waiter) admit(slots string, auto func() Capacity) (r *reservation, info QueueInfo, err error) {
	info.Limit = q.limit(auto)
	slot, _, err := firstFree(slots, info.Limit)
	if err != nil {
		return nil, info, err
	}
	defer func() {
		if r == nil && slot != nil {
			_ = slot.Close()
		}
	}()
	entries, err := os.ReadDir(slots)
	if err != nil {
		return nil, info, err
	}
	// Once queued, a failed slot probe already proves we're blocked.
	// Count all slots only for the initial snapshot or a possible win.
	if q.ticket == nil || slot != nil {
		info.Used, err = occupied(slots, entries, slot)
		if err != nil {
			return nil, info, err
		}
	}
	if slot == nil || info.Used >= info.Limit {
		info.Reason = "capacity"
	}
	last, err := q.checkAhead(slots, entries, &info, auto)
	if err != nil {
		return nil, info, err
	}
	if info.Reason == "" {
		// Prefer the warm primary even when another worktree owns slot zero.
		tree, index, err := firstFree(q.Worktree, q.replicas(auto, info.Used))
		if err != nil {
			return nil, info, err
		}
		if tree != nil {
			return &reservation{slot, tree, index, info.Limit}, info, nil
		}
		info.Reason = "workspace"
	}
	if q.ticket == nil {
		err = q.join(slots, last)
	}
	return nil, info, err
}

// A lower job limit or a workspace held by cleanup must not strand slots.
// In sorted ticket order, yield to the first request that could run now.
func (q *waiter) checkAhead(slots string, entries []os.DirEntry, info *QueueInfo, auto func() Capacity) (uint64, error) {
	var last uint64
	for _, entry := range entries {
		name := entry.Name()
		if q.ticket != nil && name == filepath.Base(q.ticket.Name()) {
			break
		}
		number, ok := strings.CutPrefix(name, "wait-")
		if !ok || len(number) != 20 {
			continue
		}
		n, err := strconv.ParseUint(number, 10, 64)
		if err != nil {
			continue
		}
		last = n
		// Count live tickets on arrival. On subsequent polls a blocked
		// worker only needs an approximate position for its retry timer.
		if info.Reason != "" && q.ticket != nil {
			info.Ahead++
			continue
		}
		req, err := earlierRequest(filepath.Join(slots, name))
		if err != nil {
			return 0, err
		}
		if req == nil {
			continue
		}
		info.Ahead++
		if info.Reason != "" {
			continue
		}
		limit := req.limit(auto)
		if info.Used >= limit {
			// Do not continually refill a surplus slot ahead of an older
			// job that needs the running count to drain.
			if q.Light && q.MaxJobs == 0 && req.MaxJobs == 0 && info.Used >= auto().Jobs() {
				info.Reason = "earlier request"
			}
			continue
		}
		// A broken worktree fails its own request, not the whole queue.
		tree, _, err := firstFree(req.Worktree, req.replicas(auto, info.Used))
		if err == nil && tree != nil {
			_ = tree.Close()
			info.Reason = "earlier request"
		}
	}
	return last, nil
}
