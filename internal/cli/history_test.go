package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
)

func TestProfileHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for i, spans := range [][]build.Span{
		{{ID: 1, Stage: "link", Duration: time.Millisecond, Estimate: time.Second, After: []int{}}},
		nil,
	} {
		r := build.Run{Started: time.Now(), Profile: true, Spans: spans, Execution: time.Second, Status: "succeeded"}
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
		out, err := run(filepath.Join(home, "config.toml"), "history", "show", []string{"1", "2"}[i])
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (!strings.Contains(out, "Critical path: 1ms (declared spans [1])") || !strings.Contains(out, "measured 1ms estimate 1s")) || i == 1 && !strings.Contains(out, "opaque execution") {
			t.Fatalf("profile: %s", out)
		}
	}
}

func TestHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.toml")
	dir := filepath.Join(home, "app", "subdir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "app", "nova.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if _, err := run(config, "builders", "add", "mac", "--host", "mac-builder"); err != nil {
		t.Fatal(err)
	}
	// Fail locally before attempting SSH. The original error stays intact.
	out, err := run(config, "run", "--artifact", "../outside", "--", "make", "two words", "", "a\nb")
	if out != "" || err == nil || !strings.Contains(err.Error(), "../outside") {
		t.Fatalf("run: %q, %v", out, err)
	}
	if _, err := run(config, "builders", "remove", "mac"); err != nil {
		t.Fatal(err)
	}
	out, err = run(config, "history", "--project", "app", "-b", "mac")
	if err != nil || !strings.Contains(out, `make "two words" "" "a\nb"`) || !strings.Contains(out, "failed") {
		t.Fatalf("list: %q, %v", out, err)
	}
	for _, args := range [][]string{{"--project", "subdir"}, {"-b", "mac-builder"}} {
		if out, err := run(config, append([]string{"history"}, args...)...); err != nil || out != "No builds found.\n" {
			t.Fatalf("filter %v: %q, %v", args, out, err)
		}
	}
	out, err = run(config, "history", "show", "1")
	if err != nil || !strings.Contains(out, "Failure phase: preparing") || !strings.Contains(out, "Directory: subdir") ||
		!strings.Contains(out, "Builder: mac") || strings.Contains(out, "Command exit:") {
		t.Fatalf("show: %q, %v", out, err)
	}
	if _, err := run(config, "history", "show", "2"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown build: %v", err)
	}
}
