package history

import (
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestPressureHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	now := time.Date(2026, 12, 16, 23, 59, 59, 0, time.UTC)
	enqueue := func(fleet string) (Pressure, *build.Run) {
		r := &build.Run{Started: now, Status: build.Queued, Argv: []string{"make", "check"}}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		q, err := s.Waiting(ctx, r.ID, "vm", fleet)
		if err != nil {
			t.Fatal(err)
		}
		return q, r
	}
	q, _ := enqueue("a/b")
	enqueue("b/c")
	if n, d, err := q.Demand(ctx, 2); err != nil || n != 1 || d != 0 {
		t.Fatal(n, d, err)
	}
	for i := range 3 {
		other, r := enqueue("a/b")
		if err := other.Start(ctx, 3, now); err != nil {
			t.Fatal(err)
		}
		if err := other.Finish("won", 10*time.Second); err != nil {
			t.Fatal(err)
		}
		r.Execution = time.Second
		r.Status = "succeeded"
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		if short, err := q.Short(ctx); err != nil || short != (i == 2) {
			t.Fatal(short, err)
		}
		boot, starts, err := s.Capacity(ctx, "vm", now)
		if err != nil || starts != i+1 || (boot == 10*time.Second) != (i == 2) {
			t.Fatal(boot, starts, err)
		}
	}
	if err := q.Start(ctx, 3, now); err == nil {
		t.Fatal("exceeded budget")
	}
	if err := q.Start(ctx, 3, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := q.Demand(ctx, 1); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := q.Finish("failed", 0); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get(q.id)
	if err != nil || len(r.Admissions) != 1 || r.Admissions[0].Failure != "provider start" {
		t.Fatalf("missing failed start: %+v, %v", r.Admissions, err)
	}
}
