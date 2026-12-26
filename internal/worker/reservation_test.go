package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAdmissionOrder(t *testing.T) {
	order, _ := orderedBurst(t, 20)
	if !slices.IsSorted(order) {
		t.Fatalf("waiters overtook each other: %v", order)
	}
}

func TestLightAdmission(t *testing.T) {
	slots := t.TempDir()
	c := Capacity{CPUs: 10, Memory: 16 << 30}
	auto := func() Capacity { return c }
	for range 2 {
		r, err := reserve(t.Context(), slots, t.TempDir(), 2, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.release()
	}
	q := waiter{queueRequest: queueRequest{Worktree: t.TempDir(), Light: true}}
	defer q.leave()
	r, _, err := q.admit(slots, auto)
	if err != nil || r == nil || r.limit != 3 {
		t.Fatalf("unused capacity: %+v %v", r, err)
	}
	r.release()
	c.Pressure = true
	if r, info, err := q.admit(slots, auto); err != nil || r != nil || info.Limit != 1 {
		t.Fatalf("pressure: %+v %v", info, err)
	}
	q.leave()
	c.Pressure = false
	older := waiter{queueRequest: queueRequest{Worktree: t.TempDir()}}
	defer older.leave()
	if r, _, err := older.admit(slots, auto); err != nil || r != nil {
		t.Fatal("unexpected full-size admission")
	}
	if r, info, err := q.admit(slots, auto); err != nil || r != nil || info.Reason != "earlier request" {
		t.Fatalf("starved earlier job: %+v %v", info, err)
	}
}

func TestAdmissionEligibility(t *testing.T) {
	for _, reason := range []string{"capacity", "workspace"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			slots, older, other := t.TempDir(), t.TempDir(), t.TempDir()
			// Either an existing job exceeds the older client's limit of
			// one, or a collector holds its only usable workspace replica.
			path, limit := filepath.Join(slots, "1.lock"), 2
			if reason == "workspace" {
				path, limit = filepath.Join(older, "0.lock"), 1
			}
			blocker, err := tryLock(path)
			if err != nil || blocker == nil {
				t.Fatal("hold lock", err)
			}
			defer func() { _ = blocker.Close() }()
			notices := 0
			first, err := reserve(ctx, slots, older, 1, func(info QueueInfo) error {
				notices++
				if info.Reason != reason || info.Ahead != 0 || info.Limit != 1 {
					t.Fatalf("unexpected queue snapshot: %+v", info)
				}
				// Keep the older request between polls while both newcomers
				// make their decisions. Only the first may pass it.
				next, err := reserve(ctx, slots, other, limit, func(QueueInfo) error {
					return errors.New("stranded a usable slot")
				})
				if err != nil {
					t.Fatal(err)
				}
				next.release()
				if err := blocker.Close(); err != nil {
					t.Fatal(err)
				}
				stop := errors.New("withdraw")
				r, err := reserve(ctx, slots, other, limit, func(info QueueInfo) error {
					if info.Reason != "earlier request" || info.Ahead != 1 || info.Used != 0 {
						t.Fatalf("unexpected queue snapshot: %+v", info)
					}
					return stop
				})
				if r != nil || !errors.Is(err, stop) {
					t.Fatalf("new arrival passed a runnable waiter: %v, %v", r, err)
				}
				return nil
			})
			if err != nil || notices != 1 {
				t.Fatalf("older job: %d busy notices, %v", notices, err)
			}
			first.release()
			if paths, err := filepath.Glob(filepath.Join(slots, "wait-*")); err != nil || len(paths) != 0 {
				t.Fatalf("left tickets after withdrawal: %v, %v", paths, err)
			}
		})
	}
}

// Start one waiter at a time behind a held slot. The busy notice establishes
// arrival order without assuming anything about goroutine scheduling.
func orderedBurst(t testing.TB, n int) ([]int, []time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	base := t.TempDir()
	slots := filepath.Join(base, "slots")
	blocker, err := reserve(ctx, slots, filepath.Join(base, "holder"), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		id  int
		r   *reservation
		err error
	}
	done := make(chan result, n)
	for i := range n {
		queued := make(chan struct{})
		go func() {
			r, err := reserve(ctx, slots, filepath.Join(base, fmt.Sprint(i)), 1, func(QueueInfo) error {
				close(queued)
				return nil
			})
			done <- result{i, r, err}
		}()
		select {
		case <-queued:
		case got := <-done:
			blocker.release()
			t.Fatalf("waiter %d returned before release: %v", got.id, got.err)
		}
	}
	start := time.Now()
	blocker.release()
	var order []int
	var waits []time.Duration
	for range n {
		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		order = append(order, got.id)
		waits = append(waits, time.Since(start))
		got.r.release()
	}
	return order, waits
}

func BenchmarkAdmissionOrder(b *testing.B) {
	var waits []time.Duration
	var overtakes int
	for range b.N {
		order, elapsed := orderedBurst(b, 20)
		waits = append(waits, elapsed...)
		for i, id := range order {
			for _, later := range order[:i] {
				if later > id {
					overtakes++
				}
			}
		}
	}
	b.ReportMetric(float64(overtakes)/float64(b.N), "overtakes/burst")
	slices.Sort(waits)
	for _, p := range []int{50, 95, 100} {
		b.ReportMetric(waits[(len(waits)*p-1)/100].Seconds()*1000, fmt.Sprintf("p%d-ms", p))
	}
}

// Hold both normal slots for 200 ms, then measure the queue experienced by
// ten simultaneous 20 ms commands. Replay the same admission decisions and
// locks on every host without relying on the benchmark machine's capacity.
func BenchmarkLightAdmission(b *testing.B) {
	const short = 10
	capacity := func() Capacity { return Capacity{CPUs: 10, Memory: 16 << 30} }
	slots := b.TempDir()
	var worktrees [short + 2]string
	for i := range worktrees {
		worktrees[i] = b.TempDir()
	}
	for _, light := range []bool{false, true} {
		b.Run(fmt.Sprintf("light=%t", light), func(b *testing.B) {
			var waits []time.Duration
			for b.Loop() {
				// One admission gate, no polling delay. At each completion the
				// oldest waiting request is the next to try the freed slot.
				finished := make(chan *reservation, len(worktrees))
				active := 0
				start := time.Now()
				for i, dir := range worktrees {
					q := waiter{queueRequest: queueRequest{Worktree: dir, Light: light && i >= 2}}
					for {
						r, _, err := q.admit(slots, capacity)
						if err != nil || (r == nil && active == 0) {
							q.leave()
							b.Fatalf("admission stalled: %v", err)
						}
						if r == nil {
							(<-finished).release()
							active--
							continue
						}
						q.leave()
						work := 200 * time.Millisecond
						if i >= 2 {
							waits = append(waits, time.Since(start))
							work = 20 * time.Millisecond
						}
						active++
						time.AfterFunc(work, func() { finished <- r })
						break
					}
				}
				for range active {
					(<-finished).release()
				}
			}
			slices.Sort(waits)
			for _, p := range []int{50, 95} {
				b.ReportMetric(waits[(len(waits)*p-1)/100].Seconds()*1000, fmt.Sprintf("p%d-queue-ms", p))
			}
		})
	}
}
