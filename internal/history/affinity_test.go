package history

import (
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestRepositoryEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	r := build.Run{Root: "current", RepositoryID: "common", Workspace: strings.Repeat("a", 64), Head: "new", Dir: ".", Argv: []string{"make", "check"}}
	p := Candidate{Name: "primary", Platform: "linux/amd64", Hint: build.WorkspaceHint{Tools: "compiler", Generation: "warm"}}
	f := Candidate{Name: "other", Platform: p.Platform, Hint: build.WorkspaceHint{Tools: "compiler"}}
	save := func(c Candidate, linked bool, duration time.Duration) {
		t.Helper()
		v := r
		v.Head = "old"
		v.Hint, v.Builder, v.Platform = c.Hint, c.Name, c.Platform
		if linked {
			v.Root, v.Workspace, v.Hint.Generation = "linked", strings.Repeat("b", 64), "another"
		}
		v.ColdWorkspace = c.Hint.Generation == ""
		v.Usage = &build.Usage{Wall: duration}
		v.Started, v.Execution, v.Total, v.Status = now.Add(-48*time.Hour), duration, duration, "succeeded"
		if err := store.Save(&v); err != nil {
			t.Fatal(err)
		}
	}
	estimate := func() Estimate {
		ts, err := store.RecentTimings(t.Context(), r.Root, r.RepositoryID, now)
		if err != nil {
			t.Fatal(err)
		}
		return ts.Estimate(r.Dir, r.Argv, p.Name, p.Platform)
	}
	forecast := func() *build.Affinity { return Forecast(t.Context(), &r, p, f, now) }
	for i := range 5 {
		save(p, true, time.Second)
		save(f, true, 5*time.Second)
		if i < 4 && (forecast().Limit != 0 || estimate().Samples > 0) {
			t.Fatal("borrowed sparse timings")
		}
	}
	if a := forecast(); a.Limit != 500*time.Millisecond || !strings.Contains(a.Reason, "repository") || !estimate().Linked {
		t.Fatalf("missing repository evidence: %+v", a)
	}
	r.RepositoryID = "different"
	if forecast().Limit != 0 || estimate().Samples != 0 {
		t.Fatal("mixed repositories")
	}
	r.RepositoryID = "common"
	p.Hint.Tools = "updated"
	if forecast().Limit != 0 {
		t.Fatal("mixed toolchains")
	}
	p.Hint.Tools = "compiler"
	f.Hint.Generation = "existing"
	if forecast().Limit != 0 {
		t.Fatal("cold samples for warm candidate")
	}
	for range 3 {
		save(p, false, 3*time.Second)
	}
	if e := estimate(); e.Linked || e.Execution != 3*time.Second {
		t.Fatalf("local history lost priority: %+v", e)
	}
}

func TestAffinityForecast(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	r := build.Run{Root: "checkout", Workspace: strings.Repeat("a", 64), Dir: ".", Argv: []string{"make", "check"}, Head: "rev", Started: now.Add(-time.Hour), Status: "succeeded"}
	p := Candidate{Name: "primary", Platform: "darwin/arm64", Hint: build.WorkspaceHint{Tools: "compiler", Generation: "warm"}}
	f := Candidate{Name: "other", Platform: "linux/amd64", Hint: build.WorkspaceHint{Tools: "other compiler"}}
	record := func(c Candidate, queue, syncTime, exec time.Duration, cold, hit bool) {
		t.Helper()
		v := r
		v.Builder, v.Platform, v.Hint = c.Name, c.Platform, c.Hint
		v.ColdWorkspace = cold
		if cold {
			v.Hint.Generation = "previous"
		}
		if hit {
			v.CacheHit = &hit
		}
		v.Queue, v.Sync, v.Execution = queue, syncTime, exec
		v.Total = queue + syncTime + exec
		if err := store.Save(&v); err != nil {
			t.Fatal(err)
		}
	}
	forecast := func() *build.Affinity { return Forecast(t.Context(), &r, p, f, now) }
	for range 3 {
		record(f, 30*time.Second, 3*time.Second, 4*time.Second, true, false)
		record(p, 0, 0, time.Millisecond, false, true)
	}
	if got := forecast(); got.Limit != 0 {
		t.Fatalf("cache hits counted as executions: %+v", got)
	}
	for range 3 {
		record(p, time.Second, time.Second, time.Second, false, false)
	}
	a := forecast()
	if a.Limit != 2*time.Second || a.PrimaryCost != 2*time.Second || a.FallbackCost != 7*time.Second || a.Queue != time.Second {
		t.Fatalf("warm vs cold: %+v", a)
	}
	for _, change := range []func(*build.Run, *Candidate, *Candidate){
		func(v *build.Run, _, _ *Candidate) { v.Root = "linked" },
		func(v *build.Run, _, _ *Candidate) { v.Workspace = strings.Repeat("b", 64) },
		func(v *build.Run, _, _ *Candidate) { v.Head = "new" },
		func(v *build.Run, _, _ *Candidate) { v.Argv = []string{"make", "build"} },
		func(_ *build.Run, p, _ *Candidate) { p.Hint.Generation = "evicted" },
		func(_ *build.Run, p, _ *Candidate) { p.Hint.Tools = "upgraded" },
		func(_ *build.Run, p, _ *Candidate) { p.Platform = "linux/amd64" },
		func(_ *build.Run, _, f *Candidate) { f.Name = "ephemeral:expired" },
	} {
		v, one, two := r, p, f
		change(&v, &one, &two)
		if got := Forecast(t.Context(), &v, one, two, now); got.Limit != 0 {
			t.Errorf("incompatible: %+v", got)
		}
	}
	if got := Forecast(t.Context(), &r, p, f, now.Add(24*time.Hour)); got.Limit != 0 {
		t.Fatal("stale evidence")
	}
	for range 5 {
		record(p, 8*time.Second, time.Second, time.Second, false, false)
	}
	if got := forecast(); got.Limit != 0 || got.Queue != 8*time.Second {
		t.Fatalf("long queue: %+v", got)
	}

	r.Affinity = a
	r.Builder = f.Name
	r.Execution = 9 * time.Second
	if err := store.Save(&r); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(r.ID)
	if err != nil || got.Affinity == nil || *got.Affinity != *a || got.Execution != 9*time.Second || got.Builder != f.Name {
		t.Fatalf("prediction vs outcome: %+v %v", got, err)
	}
}
