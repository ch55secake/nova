package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/charmbracelet/x/ansi"
)

func TestNarrowSessionAndFields(t *testing.T) {
	active := []history.Observation{{Active: true, Run: build.Run{
		ID: 1234, Session: "opencode:123456789abc", Status: build.Running, Builder: "linux",
		Project: strings.Repeat("界", 20), Total: time.Minute,
	}}}
	for _, width := range []int{20, 32, 52, 80} {
		var out strings.Builder
		d := display{out: &out, width: width, color: true}
		d.field("Artifact cache hit", true)
		d.field("Alternate routes", strings.Repeat("長", 28))
		if err := d.sessions(active, true); err != nil {
			t.Fatal(err)
		}
		text := ansi.Strip(out.String())
		for _, want := range []string{"#1234", "running", "linux"} {
			if !strings.Contains(text, want) {
				t.Errorf("width %d: missing %s in %q", width, want, text)
			}
		}
		if width >= 52 && (!strings.Contains(text, "1m0s") || !strings.Contains(text, "Artifact cache hit  yes")) {
			t.Errorf("width %d: %q", width, text)
		}
		for line := range strings.Lines(text) {
			if ansi.StringWidth(line) > width {
				t.Errorf("width %d: overflow %q", width, line)
			}
		}
	}
}

func TestHistoryPreview(t *testing.T) {
	runs := []build.Run{
		{ID: 42, Status: "failed", Project: "開発", Builder: "mac-builder", Argv: []string{"make", strings.Repeat("界", 80)}},
		{ID: 41, Status: "succeeded", Project: "app", Builder: "linux-builder", Argv: []string{"make", "check"}},
	}
	for _, width := range []int{32, 60, 80, 120} {
		var out strings.Builder
		d := display{out: &out, width: width, color: true}
		if err := d.history(runs); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(ansi.Strip(out.String()), "\n"), "\n")
		if len(lines) != 3 || !strings.HasSuffix(lines[1], "…") || !strings.HasSuffix(lines[2], "make check") {
			t.Fatalf("width %d: %q", width, lines)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > width {
				t.Errorf("exceeds %d columns: %q", width, line)
			}
		}
		first, _, _ := strings.Cut(lines[1], "make")
		second, _, _ := strings.Cut(lines[2], "make")
		if ansi.StringWidth(first) != ansi.StringWidth(second) {
			t.Errorf("misaligned commands: %q", lines)
		}
	}
}
