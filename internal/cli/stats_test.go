package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
)

func TestStats(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	save := func(r build.Run) {
		t.Helper()
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
	}
	r := build.Run{Project: "app", Builder: "mac", Started: time.Now(), Status: "succeeded",
		Argv: []string{"test", "--verbose", "two words"}}
	for i := 21; i > 0; i-- {
		r.Total = time.Duration(i) * time.Second
		save(r)
	}
	r.Status = "failed"
	save(r)
	r.Builder = "linux"
	save(r)
	r.Builder, r.Project = "mac", "other"
	save(r)
	r.Project, r.Argv = "app", []string{"test", "--verbose", "two", "words"}
	save(r)

	out, err := run(path, "stats", "-n", "21", "--project", "app", "-b", "mac", "--", "test", "--verbose", "two words")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"mac 1 failed, 20 succeeded", "Total 20 10.5s 19s", "15.5s earlier, 5.5s recent"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "Retrieval") || strings.Contains(out, "linux") {
		t.Errorf("unexpected phase or builder: %s", out)
	}
	out, err = run(path, "stats", "-b", "linux")
	if err != nil || strings.TrimSpace(out) != "linux  1 failed" {
		t.Fatalf("failed-only stats: %q, %v", out, err)
	}

	r.Status, r.Retrieval = "succeeded", time.Second
	save(r)
	out, err = run(path, "stats")
	if err != nil || strings.Contains(out, "earlier") ||
		!strings.Contains(strings.Join(strings.Fields(out), " "), "Retrieval 1 1s 1s") {
		t.Fatalf("mixed workloads: %q, %v", out, err)
	}
}
