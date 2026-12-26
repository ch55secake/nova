package history

import (
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestRecentTimings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(2000000000, 0)
	base := build.Run{Root: "checkout", Dir: "src", Builder: "one", Platform: "linux/amd64", Argv: []string{"test", "two words", ""}, Started: now, Status: "succeeded", Total: 10 * time.Second, Execution: 6 * time.Second}
	save := func(r build.Run) {
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
	}
	estimate := func() Estimate {
		t.Helper()
		ts, err := store.RecentTimings(t.Context(), base.Root, base.RepositoryID, now)
		if err != nil {
			t.Fatal(err)
		}
		return ts.Estimate(base.Dir, base.Argv, base.Builder, base.Platform)
	}
	save(base)
	save(base)
	for _, change := range []func(*build.Run){
		func(r *build.Run) { r.Root = "other" },
		func(r *build.Run) { r.Dir = "." },
		func(r *build.Run) { r.Argv = []string{"test", "two", "words", ""} },
		func(r *build.Run) { r.Argv = []string{"test", "two words"} },
		func(r *build.Run) { r.Builder = "two" },
		func(r *build.Run) { r.Platform = "darwin/arm64" },
		func(r *build.Run) { r.Status = "failed" },
		func(r *build.Run) { r.Started = now.Add(-15 * 24 * time.Hour) },
		func(r *build.Run) { r.Started = now.Add(time.Hour) },
		func(r *build.Run) { r.CacheHit = new(true) },
	} {
		r := base
		change(&r)
		save(r)
	}
	if got := estimate(); got.Samples != 0 {
		t.Fatalf("mixed incomparable samples: %+v", got)
	}
	outlier := base
	outlier.Sync = time.Second
	outlier.Total = time.Hour
	outlier.Execution = 30 * time.Minute
	save(outlier)
	if got := estimate(); got.Total != base.Total || got.Execution != base.Execution || got.Samples != 3 ||
		got.Cold != outlier.Execution-base.Execution || got.Transfer != 0 {
		t.Fatalf("outlier: %+v", got)
	}
	for i := range 9 {
		r := base
		r.Total += time.Duration(i) * time.Second
		r.Sync, r.Retrieval = time.Duration(i)*time.Millisecond, time.Millisecond
		save(r)
	}
	if got := estimate(); got.Total != 14*time.Second || got.Samples != 9 || got.Transfer != 5*time.Millisecond || got.Cold != 0 {
		t.Fatalf("latest window: %+v", got)
	}
}
