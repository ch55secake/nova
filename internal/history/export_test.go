package history

import (
	"errors"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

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
	if store.QueueExport("repo", save()) {
		t.Fatal("export enabled by default")
	}
	if err := store.SetExport("repo", "demo", false); err != nil {
		t.Fatal(err)
	}
	id := save()
	if !store.QueueExport("repo", id) || store.QueueExport("other", save()) {
		t.Fatal("unexpected project selection")
	}
	offline := errors.New("offline")
	_, err = store.ExportBatch("repo", func(rows []build.Run, c ExportConfig) error {
		if c.Alias != "demo" || c.Builders || len(rows) != 1 || rows[0].ID != id || rows[0].Status != "failed" {
			t.Fatal("wrong batch")
		}
		// A concurrent build must still be able to save during upload.
		if !store.QueueExport("repo", save()) {
			t.Fatal("lost concurrent build")
		}
		return offline
	})
	if !errors.Is(err, offline) {
		t.Fatal(err)
	}
	n, err := store.ExportBatch("repo", func(rows []build.Run, c ExportConfig) error {
		if c.Pending != 2 || len(rows) != 2 {
			t.Fatal("failed upload was not retried")
		}
		return nil
	})
	if n != 2 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	for range 130 {
		if !store.QueueExport("repo", save()) {
			t.Fatal("queue failed")
		}
	}
	if c, err := store.ExportConfig("repo"); err != nil || c.Pending != 128 {
		t.Fatalf("queue bound: %+v %v", c, err)
	}
	if err := store.SetExport("repo", "new", true); err != nil {
		t.Fatal(err)
	}
	if c, err := store.ExportConfig("repo"); err != nil || c.Pending != 0 {
		t.Fatalf("changed policy retained data: %+v %v", c, err)
	}
	if !store.QueueExport("repo", save()) {
		t.Fatal("queue failed")
	}
	if err := store.SetExport("repo", "", false); err != nil {
		t.Fatal(err)
	}
	if store.QueueExport("repo", save()) {
		t.Fatal("disabled queue still accepting data")
	}
}
