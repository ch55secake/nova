package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

type queueRequest struct {
	Worktree string
	Origin   string
	MaxJobs  int
	Light    bool
	Demand   *demand `json:",omitempty"`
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
	depth  int // earlier tickets from this host at the last live scan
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

func ticketNumber(name string) (uint64, bool) {
	number, ok := strings.CutPrefix(name, "wait-")
	if !ok || len(number) != 20 {
		return 0, false
	}
	n, err := strconv.ParseUint(number, 10, 64)
	return n, err == nil
}

func liveRequest(path string) (*queueRequest, error) {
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
	last, waiting, err := q.queue(slots, entries, &info)
	if err != nil {
		return nil, info, err
	}
	var turns []string
	if info.Reason == "" && len(waiting) != 0 {
		turns = q.checkTurn(slots, waiting, &info, auto)
	}
	if info.Reason == "" {
		// Prefer the warm primary even when another worktree owns slot zero.
		tree, index, err := firstFree(q.Worktree, q.replicas(auto, info.Used))
		if err != nil {
			return nil, info, err
		}
		if tree != nil {
			if len(turns) != 0 {
				// An interrupted write loses only scheduling history, never
				// the authoritative ticket, slot or replica locks.
				data, _ := json.Marshal(turns)
				_ = os.WriteFile(filepath.Join(slots, "turns"), data, 0o600)
			} else if q.ticket != nil && len(waiting) == 0 {
				_ = os.Remove(filepath.Join(slots, "turns"))
			}
			q.leave()
			return &reservation{slot, tree, index, info.Limit}, info, nil
		}
		info.Reason = "workspace"
	}
	if q.ticket == nil {
		if info.Ahead == 0 {
			_ = os.Remove(filepath.Join(slots, "turns"))
		}
		err = q.join(slots, last)
	}
	return nil, info, err
}

// Read later tickets too when a slot opens: another host may be due a
// turn. A blocked worker only needs an approximate position for its timer
// after sending the first snapshot.
func (q *waiter) queue(slots string, entries []os.DirEntry, info *QueueInfo) (uint64, []queueRequest, error) {
	var last uint64
	var waiting []queueRequest
	earlier := true
	for _, entry := range entries {
		name := entry.Name()
		if q.ticket != nil && name == filepath.Base(q.ticket.Name()) {
			if info.Reason != "" {
				break
			}
			earlier = false
			continue
		}
		n, ok := ticketNumber(name)
		if !ok {
			continue
		}
		last = n
		if info.Reason != "" && q.ticket != nil {
			info.Ahead++
			continue
		}
		req, err := liveRequest(filepath.Join(slots, name))
		if err != nil {
			return 0, nil, err
		}
		if req == nil {
			continue
		}
		if earlier {
			info.Ahead++
		}
		waiting = append(waiting, *req)
	}
	if q.ticket == nil || info.Reason == "" {
		q.depth = 0
		others := make(map[string]bool)
		for _, req := range waiting[:info.Ahead] {
			if q.Origin == "" || req.Origin == "" || req.Origin == q.Origin {
				q.depth++
			} else {
				others[req.Origin] = true
			}
		}
		info.OtherHosts = len(others)
	}
	return last, waiting, nil
}

// Least recently served host first, then oldest eligible ticket. Keep only
// origins still in contention. If an older worker is present, everyone must
// use FIFO: it cannot yield to or pass a later ticket based on host turns.
func (q *waiter) checkTurn(slots string, waiting []queueRequest, info *QueueInfo, auto func() Capacity) []string {
	hosts := map[string]bool{q.Origin: true}
	for _, req := range waiting {
		hosts[req.Origin] = true
	}
	var turns []string
	if !hosts[""] && len(hosts) > 1 {
		if data, err := os.ReadFile(filepath.Join(slots, "turns")); err == nil {
			if json.Unmarshal(data, &turns) != nil {
				turns = nil
			}
		}
	}
	rank := slices.Index(turns, q.Origin)
	blockSurplus := false
	for i, req := range waiting {
		if info.Used >= req.limit(auto) {
			// Do not continually refill a surplus slot ahead of an older
			// job that needs the running count to drain.
			if req.MaxJobs == 0 {
				blockSurplus = true
				if i < info.Ahead && q.Light && q.MaxJobs == 0 {
					info.Reason = "earlier request"
					return nil
				}
			}
			continue
		}
		if blockSurplus && req.Light && req.MaxJobs == 0 {
			continue
		}
		if other := slices.Index(turns, req.Origin); other > rank || other == rank && i >= info.Ahead {
			continue
		}
		// A broken worktree fails its own request, not the whole queue.
		tree, _, err := firstFree(req.Worktree, req.replicas(auto, info.Used))
		if err == nil && tree != nil {
			_ = tree.Close()
			info.Reason = "earlier request"
			if i >= info.Ahead {
				info.Reason = "other host's turn"
			}
			return nil
		}
	}
	if hosts[""] {
		return nil
	}
	turns = slices.DeleteFunc(turns, func(host string) bool { return host == q.Origin || !hosts[host] })
	return append(turns, q.Origin)
}
