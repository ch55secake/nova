package cli

import (
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/charmbracelet/x/ansi"
)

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
