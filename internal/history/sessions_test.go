package history

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestSessionIdentity(t *testing.T) {
	t.Setenv("OPENCODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	if SessionID() != "" {
		t.Fatal("assigned a session to an ordinary CLI")
	}
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "private-value")
	if id := SessionID(); !strings.HasPrefix(id, "antigravity:") || strings.Contains(id, "private-value") {
		t.Fatalf("unexpected fingerprint %q", id)
	}
	t.Setenv("CODEX_THREAD_ID", "private-value")
	codex := SessionID()
	t.Chdir(t.TempDir())
	if !strings.HasPrefix(codex, "codex:") || strings.Contains(codex, "private-value") || SessionID() != codex {
		t.Fatalf("unexpected fingerprint %q", codex)
	}
	t.Setenv("OPENCODE_SESSION_ID", "private-value")
	if !strings.HasPrefix(SessionID(), "opencode:") {
		t.Fatal("agent namespace lost")
	}
}

func TestReadSessionsDuringBuild(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	filter := Filter{Limit: 20}
	if got, err := Observations(filter, false); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".nova")); !os.IsNotExist(err) {
		t.Fatal("monitor created history")
	}
	store, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	a := build.Run{Session: "opencode:a", Started: time.Now(), Status: build.Running, Project: "app", Root: "/src/app", Builder: "one"}
	b := a
	b.Session = "opencode:b"
	for _, r := range []*build.Run{&a, &b} {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	// A live reader must neither block behind nor see uncommitted changes.
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM builds"); err != nil {
		t.Fatal(err)
	}
	got, err := Observations(filter, true)
	if err != nil || len(got) != 2 || got[0].Session == got[1].Session || got[0].Execution <= 0 {
		t.Fatalf("active: %+v %v", got, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE builds SET pid=? WHERE id=?", exited.Process.Pid, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err = Observations(filter, true)
	if err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("stale live build: %+v %v", got, err)
	}
	got, err = Observations(filter, false)
	if err != nil || len(got) != 2 || got[0].Status != "interrupted" {
		t.Fatalf("stale result: %+v %v", got, err)
	}
	if r, err := store.Get(b.ID); err != nil || r.Status != build.Running {
		t.Fatalf("reader mutated history: %+v %v", r, err)
	}
}

func TestLegacySessionHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	r := build.Run{Started: time.Now(), Status: "succeeded"}
	if err := s.Save(&r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("DELETE FROM build_sessions"); err != nil {
		t.Fatal(err)
	}
	current := build.Run{Started: r.Started.Add(time.Second), Status: "succeeded"}
	if err := s.Save(&current); err != nil {
		t.Fatal(err)
	}
	mixed, err := Observations(Filter{Limit: 2}, false)
	if err != nil || len(mixed) != 2 || mixed[0].Session != "unknown" || mixed[1].Session != "legacy" {
		t.Fatalf("mixed: %+v %v", mixed, err)
	}
	for _, e := range mixed {
		if detail, err := s.Get(e.ID); err != nil || detail.Session != e.Session {
			t.Fatalf("detail: %+v %v", detail, err)
		}
	}
	if _, err := s.db.Exec("DROP TABLE build_sessions; DROP TABLE local_routes"); err != nil {
		t.Fatal(err)
	}
	got, err := Observations(Filter{Limit: 1}, false)
	if err != nil || len(got) != 1 || got[0].Session != "legacy" || got[0].CacheHit != nil {
		t.Fatalf("legacy: %+v %v", got, err)
	}
}
