package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
)

func TestSessionViews(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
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
