package worker

import (
	"testing"
	"time"
)

func TestSplitPressure(t *testing.T) {
	slots := t.TempDir()
	var sequence uint64
	join := func(host string) *waiter {
		t.Helper()
		q := &waiter{queueRequest: queueRequest{Origin: host, MaxJobs: 1, Worktree: t.TempDir()}}
		t.Cleanup(q.leave)
		if err := q.join(slots, sequence); err != nil {
			t.Fatal(err)
		}
		sequence++
		return q
	}
	query := PressureQuery{Group: "fleet", Minimum: 2}
	poll := func(q *waiter, query PressureQuery, second, want int64) {
		t.Helper()
		d, err := q.pressure(slots, query, time.Unix(second, 0))
		if err != nil || d != time.Duration(want)*time.Second {
			t.Fatalf("%s at %d: %s, %v; want %ds", q.Origin, second, d, err, want)
		}
	}
	a, b := join("one"), join("two")
	join("pinned")
	poll(a, query, 1, 0)
	poll(b, PressureQuery{Group: "other", Minimum: 2}, 2, 0)
	poll(a, query, 16, 0)
	poll(b, query, 20, 0)
	poll(a, query, 35, 15)
	poll(b, query, 35, 0) // only one origin may use the shared trigger
	poll(b, PressureQuery{}, 36, 0)
	poll(a, query, 36, 0)
	poll(b, query, 37, 0)
	poll(a, query, 38, 1)
	other := join("two")
	poll(other, query, 39, 0)
	poll(a, query, 60, 0) // host two has its own local quorum
	other.leave()
	poll(a, query, 61, 24)
	if err := b.ticket.Close(); err != nil {
		t.Fatal(err)
	}
	poll(a, query, 62, 0) // a dead worker cannot sustain pressure
	a.leave()

	short, long := join("short"), join("long")
	small := query
	small.Short = true
	poll(short, small, 100, 0)
	poll(long, query, 110, 0)
	poll(short, small, 130, 0)
	poll(long, query, 130, 20)
}
