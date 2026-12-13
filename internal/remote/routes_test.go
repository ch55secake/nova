package remote

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestRoutes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$7" in
  down) echo "link down" >&2; exit 255 ;;
  stalled) exec sleep 15 ;;
  online) exec sh -c "$8" ;;
  *) echo unexpected >&2; exit 1 ;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, primary := range []string{"down", "stalled", "online"} {
		s := SSH{Host: primary, Routes: []string{"online"}, Stderr: io.Discard}
		if _, err := s.Detect(t.Context()); err != nil || s.Host != "online" {
			t.Fatalf("%s: %v, %v", primary, s, err)
		}
		if err := s.Command(t.Context(), "true").Run(); err != nil {
			t.Fatal(err)
		}
	}
	s := SSH{Host: "down", Routes: []string{"missing"}, Stderr: io.Discard}
	if _, err := s.Detect(t.Context()); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), "link down") || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("lost route diagnostics: %v", err)
	}
	s.Host = "online"
	s.Requirements.Tools = []string{"sh", "missing-tool-123"}
	if err := s.checkRequirements(t.Context(), "linux/amd64"); !errors.Is(err, errUnavailable) {
		t.Fatalf("missing tool: %v", err)
	}
	s.Requirements.Tools = []string{"sh; echo bad"}
	if err := s.checkRequirements(t.Context(), "linux/amd64"); err == nil {
		t.Fatal("accepted shell text")
	}
	s.Requirements = workspace.Requirements{Platform: "darwin/arm64"}
	if err := s.checkRequirements(t.Context(), "linux/amd64"); !errors.Is(err, errUnavailable) {
		t.Fatalf("platform mismatch: %v", err)
	}
}

func TestOfflineFallbackBeforeDispatch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(`#!/bin/sh
echo "$7" >> "$LOG"
exit 255
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		artifacts []string
		want      string
	}{
		{"unpinned", nil, "first\nsecond\n"},
		{"artifact", []string{"bin/app"}, "first\n"},
	} {
		log := filepath.Join(dir, tc.name)
		t.Setenv("LOG", log)
		s := SSH{Host: "first", Stderr: io.Discard}
		f := &Fallback{Name: "fallback", Client: SSH{Host: "second", Stderr: io.Discard}}
		_, err := s.Run(t.Context(), &build.Run{Argv: []string{"true"}}, workspace.Manifest{}, tc.artifacts, 1, Streams{}, f)
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("unexpected error: %v", err)
		}
		if data, err := os.ReadFile(log); err != nil || string(data) != tc.want {
			t.Fatalf("%s: %q, %v", tc.name, data, err)
		}
	}
}
