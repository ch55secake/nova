package history

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestLightHint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now()
	r := build.Run{Root: "root", Dir: ".", Workspace: "primary", Builder: "host", Argv: []string{"fmt", "--check"}, Status: "succeeded",
		Hint: build.WorkspaceHint{Tools: "tools", Generation: "gen"}, Usage: &build.Usage{Wall: time.Second, CPU: time.Second / 2, MaxRSS: 32 << 20}}
	for i := range 6 {
		r.ID = 0
		r.Started = now.Add(time.Duration(i-6) * time.Minute)
		r.Usage.Pressure = i == 5
		if err := s.Save(&r); err != nil {
			t.Fatal(err)
		}
		if got := LightHint(t.Context(), &r, now); (got == r.Hint) != (i == 4) {
			t.Fatalf("sample %d: %+v", i, got)
		}
	}
}

func TestConcurrentBuilds(t *testing.T) {
	t.Setenv("HOME", filepath.Join(t.TempDir(), "client ?#1"))
	const clients = 8
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			store, err := Open()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = store.Close() }()
			r := build.Run{
				Started: time.Now(), Project: "app", Builder: fmt.Sprintf("builder%d", i%2),
				Argv: []string{"make", "two words", "", fmt.Sprint(i)}, Status: build.Running,
			}
			if err := store.Save(&r); err != nil {
				t.Error(err)
				return
			}
			id := r.ID
			r.Status = "succeeded"
			r.ExitCode = new(int)
			r.Download = build.Transfer{Files: 1, Bytes: 1024}
			r.Artifacts = []build.Artifact{{Path: "target/test", Size: 2048}}
			r.Admissions = []build.Admission{
				{Builder: "primary", Status: "low_space", Limit: 1},
				{Builder: r.Builder, Status: "reserved", Limit: 2, Used: 2, Ahead: i, Reason: "capacity"},
			}
			r.Execution = 1234 * time.Millisecond
			r.Usage = &build.Usage{Wall: time.Second, CPU: 2 * time.Second, MaxRSS: 987654, Pressure: i%2 == 0}
			if err := store.Save(&r); err != nil {
				t.Error(err)
				return
			}
			got, err := store.Get(id)
			if err != nil || got.Status != "succeeded" || got.ExitCode == nil || *got.ExitCode != 0 ||
				!slices.Equal(got.Argv, r.Argv) || !slices.Equal(got.Artifacts, r.Artifacts) || !slices.Equal(got.Admissions, r.Admissions) ||
				got.Usage == nil || *got.Usage != *r.Usage || got.Execution != r.Execution || got.Download != r.Download || !got.Started.Equal(r.Started) {
				t.Errorf("record %d: %+v, %v", id, got, err)
			}
		})
	}
	wg.Wait()
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	runs, err := store.List(Filter{Limit: 20})
	if err != nil || len(runs) != clients {
		t.Fatalf("got %d builds: %v", len(runs), err)
	}
	filtered, err := store.List(Filter{Builder: "builder1", Project: "app", Limit: 2})
	if err != nil || len(filtered) != 2 || filtered[0].ID <= filtered[1].ID ||
		filtered[0].Builder != "builder1" || filtered[1].Builder != "builder1" {
		t.Fatalf("filtered list: %+v, %v", filtered, err)
	}
	var mode string
	if err := store.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode: %s, %v", mode, err)
	}
	info, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".nova", "history.db"))
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("history permissions: %v, %v", info, err)
	}
}

func TestRecoverInterrupted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	active := build.Run{Started: time.Now(), Status: build.Running}
	stale := build.Run{Started: time.Now(), Status: build.Syncing}
	for _, r := range []*build.Run{&active, &stale} {
		if err := first.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := first.db.Exec("UPDATE builds SET pid = ? WHERE id = ?", exited.Process.Pid, stale.ID); err != nil {
		t.Fatal(err)
	}
	second, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if got, err := second.Get(active.ID); err != nil || got.Status != build.Running || got.Total <= 0 {
		t.Fatalf("active: %+v, %v", got, err)
	}
	if got, err := first.Get(stale.ID); err != nil || got.Status != "interrupted" || got.FailedPhase != build.Syncing || got.ExitCode != nil {
		t.Fatalf("interrupted: %+v, %v", got, err)
	}
}
