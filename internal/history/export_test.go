package history

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestSaveAndQueue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENCODE_SESSION_ID", "ses_example123")
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.SetExport(GlobalExport, GlobalExport, false); err != nil {
		t.Fatal(err)
	}
	r := build.Run{Started: time.Now(), RepositoryID: "repo", Status: build.Running}
	if queued, err := s.SaveAndQueue(&r, "demo"); err != nil || queued {
		t.Fatalf("active run: %t %v", queued, err)
	}
	id := r.ID
	r.Status, r.Execution = "succeeded", time.Second
	if queued, err := s.SaveAndQueue(&r, "demo"); err != nil || !queued || r.ID != id {
		t.Fatalf("finished run: %t %v", queued, err)
	}
	// Reopen before delivery, as after an exit between commit and launch.
	reader, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	n, err := reader.ExportBatch("repo", func(rows []build.Run, c ExportConfig, _ ExportWindow) error {
		if len(rows) != 1 || rows[0].ID != id || rows[0].Status != "succeeded" ||
			rows[0].ExportTask != "52194f2328850a79a9bb0e61f0af43e9" || !c.Inherited || c.Alias != "demo" {
			t.Fatal("missing committed build or incorrect attribution")
		}
		return nil
	})
	if n != 1 || err != nil {
		t.Fatalf("delivery: %d %v", n, err)
	}
	if err := reader.SetExport("repo", "", false); err != nil {
		t.Fatal(err)
	}
	r.ID = 0
	if queued, err := s.SaveAndQueue(&r, "demo"); err != nil || queued {
		t.Fatalf("excluded repository: %t %v", queued, err)
	}
}

func TestSaveDespiteQueueFailure(t *testing.T) {
	for _, action := range []string{"ABORT", "ROLLBACK"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("OPENCODE_SESSION_ID", "ses_example123")
			s, err := Open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.SetExport(GlobalExport, GlobalExport, true); err != nil {
				t.Fatal(err)
			}
			// Fail after writing both the inherited name and the queue row.
			if _, err := s.db.Exec(fmt.Sprintf(`CREATE TRIGGER break_task BEFORE INSERT ON export_tasks
				BEGIN SELECT RAISE(%s,'task unavailable'); END`, action)); err != nil {
				t.Fatal(err)
			}
			r := build.Run{Started: time.Now(), RepositoryID: "repo", Status: "failed", FailedPhase: build.Running}
			if queued, err := s.SaveAndQueue(&r, "demo"); err != nil || queued {
				t.Fatalf("save: %t %v", queued, err)
			}
			if got, err := s.Get(r.ID); err != nil || got.Status != "failed" || got.FailedPhase != build.Running {
				t.Fatalf("lost build: %v", err)
			}
			if c, err := s.ExportConfig("repo"); err != nil || c.Pending != 0 || c.Alias != "" {
				t.Fatalf("leaked partial queue state: %+v %v", c, err)
			}
		})
	}
}

func TestExportEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.SetExport("repo", "demo", false); err != nil {
		t.Fatal(err)
	}
	r := build.Run{Started: time.Now(), Status: "succeeded", Execution: time.Second,
		CacheHit: new(false), Shared: &build.SharedResult{Status: "miss", Lookup: time.Millisecond},
		Hint: build.WorkspaceHint{Tools: "private-tools", Generation: "private-generation"}}
	if err := s.Save(&r); err != nil || !s.QueueProjectExport("repo", "demo", r.ID) {
		t.Fatalf("queue: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO pressure(build_id,provider,fleet,queued_ns,provision_ns)
		VALUES(?,'private','private',1,123456)`, r.ID); err != nil {
		t.Fatal(err)
	}
	bad := build.Run{Started: time.Now(), Status: "failed", Execution: time.Second}
	if err := s.Save(&bad); err != nil || !s.QueueProjectExport("repo", "demo", bad.ID) {
		t.Fatalf("queue: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO shared_results VALUES(?, '{"read_bytes":42,"lookup_ns":"bad"}')`, bad.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExportBatch("repo", func(rows []build.Run, _ ExportConfig, _ ExportWindow) error {
		for _, v := range rows {
			if v.ID == r.ID {
				if v.CacheHit == nil || *v.CacheHit || !v.TrackWorkspace || v.ColdWorkspace ||
					v.ExportProvision != 123456 || v.Shared == nil || *v.Shared != *r.Shared {
					t.Fatal("missing recorded evidence")
				}
			} else if v.Shared != nil || v.CacheHit != nil || v.TrackWorkspace || v.ExportProvision != 0 {
				t.Fatal("invalid or absent evidence exported")
			}
		}
		return nil
	})
	if err != nil || n != 2 {
		t.Fatalf("delivery: %d %v", n, err)
	}
}

// Measure the foreground history path only, without starting a real uploader.
func BenchmarkForegroundHistory(b *testing.B) {
	b.Setenv("OPENCODE_SESSION_ID", "ses_example123")
	for _, mode := range []string{"off", "on", "full-offline"} {
		b.Run(mode, func(b *testing.B) {
			b.Setenv("HOME", b.TempDir())
			s, err := Open()
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if mode != "off" {
				if err := s.SetExport("repo", "demo", false); err != nil {
					b.Fatal(err)
				}
			}
			save := func() {
				r := build.Run{Started: time.Now(), Status: "succeeded", Execution: time.Second,
					RepositoryID: "repo", Argv: []string{"go", "test"}, Total: 2 * time.Second, CacheHit: new(false)}
				if queued, err := s.SaveAndQueue(&r, "demo"); err != nil || queued != (mode != "off") {
					b.Fatalf("save and queue: %v", err)
				}
			}
			if mode == "full-offline" {
				for range 128 {
					save()
				}
			}
			var samples []time.Duration
			for b.Loop() {
				start := time.Now()
				save()
				samples = append(samples, time.Since(start))
				if mode == "on" && len(samples)%32 == 0 {
					b.StopTimer()
					if _, err := s.ExportBatch("repo", func([]build.Run, ExportConfig, ExportWindow) error { return nil }); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
			}
			slices.Sort(samples)
			b.ReportMetric(float64(samples[(95*len(samples)-1)/100].Nanoseconds())/1000, "p95-us")
			c, err := s.ExportConfig("repo")
			if err != nil || mode == "full-offline" && c.Pending != 128 {
				b.Fatalf("pending: %d %v", c.Pending, err)
			}
		})
	}
}

func TestExportQueue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	save := func() int64 {
		t.Helper()
		r := build.Run{Status: "failed", Started: time.Now(), Execution: time.Second}
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	if store.QueueProjectExport("repo", "demo", save()) {
		t.Fatal("export enabled by default")
	}
	if err := store.SetExport("repo", "demo", false); err != nil {
		t.Fatal(err)
	}
	id := save()
	t.Setenv("OPENCODE_SESSION_ID", "ses_example123")
	if !store.QueueProjectExport("repo", "demo", id) || store.QueueProjectExport("other", "other", save()) {
		t.Fatal("unexpected project selection")
	}
	offline := errors.New("offline")
	t.Setenv("OPENCODE_SESSION_ID", "")
	var start int64
	_, err = store.ExportBatch("repo", func(rows []build.Run, c ExportConfig, w ExportWindow) error {
		start = w.SinceMS
		if start <= 0 || w.Failures != 0 {
			t.Fatalf("initial window: %+v", w)
		}
		if c.Alias != "demo" || c.Builders || len(rows) != 1 || rows[0].ID != id || rows[0].Status != "failed" {
			t.Fatal("wrong batch")
		}
		if rows[0].ExportTask != "52194f2328850a79a9bb0e61f0af43e9" {
			t.Fatal("queued task does not match Caelum's OpenCode identity")
		}
		// A concurrent build must still be able to save during upload.
		if !store.QueueProjectExport("repo", "demo", save()) {
			t.Fatal("lost concurrent build")
		}
		return offline
	})
	if !errors.Is(err, offline) {
		t.Fatal(err)
	}
	n, err := store.ExportBatch("repo", func(rows []build.Run, c ExportConfig, w ExportWindow) error {
		if w.SinceMS != start || w.Failures != 1 {
			t.Fatalf("retry window: %+v", w)
		}
		if c.Pending != 2 || len(rows) != 2 {
			t.Fatal("failed upload was not retried")
		}
		for _, r := range rows {
			if (r.ID == id) != (r.ExportTask != "") {
				t.Fatal("retry attributed a build to the wrong session")
			}
		}
		return nil
	})
	if n != 2 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	for range 130 {
		if !store.QueueProjectExport("repo", "demo", save()) {
			t.Fatal("queue failed")
		}
	}
	if c, err := store.ExportConfig("repo"); err != nil || c.Pending != 128 {
		t.Fatalf("queue bound: %+v %v", c, err)
	}
	for i := range int64(2) {
		_, err := store.ExportBatch("repo", func(rows []build.Run, c ExportConfig, w ExportWindow) error {
			if len(rows) != 32 || c.Pending != 128 || w.Failures != i {
				t.Fatalf("full queue: %d %+v %+v", len(rows), c, w)
			}
			return offline
		})
		if !errors.Is(err, offline) {
			t.Fatal(err)
		}
	}
	if err := store.SetExport("repo", "new", true); err != nil {
		t.Fatal(err)
	}
	if c, err := store.ExportConfig("repo"); err != nil || c.Pending != 0 {
		t.Fatalf("changed policy retained data: %+v %v", c, err)
	}
	if !store.QueueProjectExport("repo", "demo", save()) {
		t.Fatal("queue failed")
	}
	_, err = store.ExportBatch("repo", func(_ []build.Run, _ ExportConfig, w ExportWindow) error {
		if w.Failures != 0 {
			t.Fatal("failures crossed policy change")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetExport("repo", "", false); err != nil {
		t.Fatal(err)
	}
	if store.QueueProjectExport("repo", "demo", save()) {
		t.Fatal("disabled queue still accepting data")
	}
}

func TestUnavailableExportWindow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.SetExport("repo", "demo", false); err != nil {
		t.Fatal(err)
	}
	r := build.Run{Status: "succeeded", Started: time.Unix(100, 0), Execution: time.Second}
	if err := store.Save(&r); err != nil || !store.QueueProjectExport("repo", "demo", r.ID) {
		t.Fatalf("queue: %v", err)
	}
	if _, err := store.db.Exec(`DROP TABLE export_failures`); err != nil {
		t.Fatal(err)
	}
	n, err := store.ExportBatch("repo", func(_ []build.Run, _ ExportConfig, w ExportWindow) error {
		if w.SinceMS != 0 {
			t.Fatal("reported unavailable counters")
		}
		return nil
	})
	if err != nil || n != 1 {
		t.Fatalf("delivery: %d %v", n, err)
	}
}

func TestGlobalExport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	set := func(repo, alias string) {
		t.Helper()
		if err := store.SetExport(repo, alias, false); err != nil {
			t.Fatal(err)
		}
	}
	queue := func(repo string) bool {
		t.Helper()
		r := build.Run{Status: "succeeded", Started: time.Now(), Execution: time.Second}
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
		return store.QueueProjectExport(repo, "primary", r.ID)
	}
	set("private", "")
	set("custom", "demo")
	set(GlobalExport, GlobalExport)
	if queue("private") || !queue("custom") || !queue("new") {
		t.Fatal("unexpected global selection")
	}
	n, err := store.ExportBatch("new", func(rows []build.Run, c ExportConfig, _ ExportWindow) error {
		if c.Alias != "primary" || !c.Inherited || c.Builders {
			t.Fatalf("unexpected policy: %+v", c)
		}
		return nil
	})
	if err != nil || n != 1 {
		t.Fatalf("export: %d %v", n, err)
	}
	if !queue("new") {
		t.Fatal("could not requeue")
	}
	set(GlobalExport, "")
	if queue("new") {
		t.Fatal("global export still active")
	}
	set(GlobalExport, GlobalExport)
	if c, err := store.ExportConfig("new"); err != nil || c.Pending != 0 {
		t.Fatalf("inherited queue survived disable: %+v %v", c, err)
	}
	if c, err := store.ExportConfig("custom"); err != nil || c.Pending != 1 || c.Alias != "demo" {
		t.Fatalf("explicit setting lost: %+v %v", c, err)
	}
	if queue("private") {
		t.Fatal("exclusion lost")
	}
}
