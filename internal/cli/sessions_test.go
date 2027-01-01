package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
)

func TestStatusSnapshot(t *testing.T) {
	home, _ := testHome(t)
	t.Chdir(home)
	path := filepath.Join(home, "config.toml")
	out, err := run(path, "status")
	if err != nil || !strings.Contains(out, "no Git worktree") || !strings.Contains(out, "nova builders add") ||
		!strings.Contains(out, "Active builds: none") {
		t.Fatalf("unconfigured: %q, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".nova", "history.db")); !os.IsNotExist(err) {
		t.Fatalf("status created history: %v", err)
	}
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("nova.toml", nil, 0600); err != nil {
		t.Fatal(err)
	}
	store := openStore(t)
	for _, name := range []string{"first", "second"} {
		if _, err := run(path, "builders", "add", name); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(&build.Run{Started: time.Now(), Status: build.Running, Builder: name, Project: "app"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(&build.Run{Started: time.Now(), Status: "failed", Builder: "first"}); err != nil {
		t.Fatal(err)
	}
	out, err = run(path, "status")
	if err != nil || !strings.Contains(out, "Routing: enabled (nova.toml)") || !strings.Contains(out, "first (default), second") ||
		!strings.Contains(out, "Active builds: 2") || strings.Count(out, "running") != 2 || strings.Contains(out, "failed") {
		t.Fatalf("snapshot: %q, %v", out, err)
	}
	out, err = run(path, "status", "-b", "second")
	if err != nil || strings.Contains(out, "first") || !strings.Contains(out, "Active builds: 1") || !strings.Contains(out, "#2") {
		t.Fatalf("filtered: %q, %v", out, err)
	}
}

func openStore(t testing.TB) *history.Store {
	t.Helper()
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestBuildOrigin(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("OPENCODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	if buildOrigin(true) != "manual" || buildOrigin(false) != "unknown" {
		t.Fatal("terminal attribution")
	}
	t.Setenv("CI", "true")
	if buildOrigin(true) != "unknown" {
		t.Fatal("CI marked manual")
	}
	t.Setenv("CODEX_THREAD_ID", "agent")
	if buildOrigin(true) != history.SessionID() || buildOrigin(false) != history.SessionID() {
		t.Fatal("lost agent identity")
	}
}

func TestSessionViews(t *testing.T) {
	home, _ := testHome(t)
	path := filepath.Join(home, "config.toml")
	store := openStore(t)
	for i, status := range []string{"succeeded", "succeeded", "failed", "cancelled", build.Running, build.Queued} {
		r := build.Run{Session: "codex:abc", Status: status, Started: time.Now(), Project: "app", Root: "/src/app", Builder: "linux", Argv: []string{"make", "check"}}
		if i < 2 {
			hit := i == 1
			r.CacheHit = &hit
			r.Execution = time.Duration(i+1) * time.Second
			r.Queue = time.Millisecond
		}
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
	}
	if err := history.RecordLocal("codex:abc", "/src/other", "cargo", "local"); err != nil {
		t.Fatal(err)
	}
	if err := history.RecordLocal("opencode:def", "/src/app", "make", "skipped"); err != nil {
		t.Fatal(err)
	}
	if err := history.RecordLocal("opencode:def", "/src/another", "go", "local"); err != nil {
		t.Fatal(err)
	}
	completed := build.Run{Session: "opencode:def", Status: "failed", Started: time.Now().Add(-time.Minute), Project: "app", Root: "/src/app", Builder: "mac"}
	if err := store.Save(&completed); err != nil {
		t.Fatal(err)
	}
	check := func(args ...string) string {
		t.Helper()
		out, err := run(path, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.Join(strings.Fields(out), " ")
	}
	got := check("sessions")
	if out := check("sessions", "--since", "30s", "--project", "app"); strings.Contains(out, "failed mac") || !strings.Contains(out, "skipped") {
		t.Fatal(out)
	}
	if out := check("stats", "--sessions", "--since", time.Now().Add(time.Hour).Format(time.RFC3339)); out != "No matching session activity." {
		t.Fatal(out)
	}
	for _, view := range []string{"stats", "history"} {
		if out := check(view, "--since", "30s", "-n", "1"); strings.Contains(out, "mac") || !strings.Contains(out, "linux") {
			t.Fatal(out)
		}
		if out := check(view, "--since", "2100-01-01"); out != "No builds found." {
			t.Fatal(out)
		}
	}
	for _, invalid := range []string{"0", "-1h", "yesterday", "2026-02-30", "9999-12-31"} {
		if _, err := run(path, "sessions", "--since", invalid); err == nil || !strings.Contains(err.Error(), "--since") {
			t.Fatalf("%s: %v", invalid, err)
		}
	}
	for _, part := range []string{"codex:abc other local", "opencode:def app skipped", "opencode:def app failed mac", "running linux", "queued linux"} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q in %q", part, got)
		}
	}
	if got := check("sessions", "--live"); strings.Contains(got, "other") || strings.Count(got, "codex:abc") != 2 {
		t.Fatal(got)
	}
	got = check("stats", "--sessions")
	for _, part := range []string{"2 active, 2 succeeded, 1 failed, 1 cancelled, 1 local", "1 skipped", "Median queue 1ms, execution 1.5s", "Artifact cache 1/2 hits"} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q in %q", part, got)
		}
	}
	if got := check("stats", "--sessions", "-b", "linux", "--", "make", "check"); strings.Contains(got, "local") || strings.Contains(got, "skipped") || !strings.Contains(got, "2 succeeded") {
		t.Fatal(got)
	}
	if got := check("sessions", "--project", "other"); !strings.Contains(got, "cargo") || strings.Contains(got, "linux") {
		t.Fatal(got)
	}
	if got := check("history", "show", "2"); !strings.Contains(got, "Session: codex:abc") || !strings.Contains(got, "Artifact cache hit: true") {
		t.Fatal(got)
	}
}
