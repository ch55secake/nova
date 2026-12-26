package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/workspace"
)

func TestAffectedSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	write := func(name, value string) {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("x.go", "package x")
	write("y.go", "package x")
	write("z.go", "package x")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "base")
	write("x.go", "package x\n// staged")
	git("add", "x.go")
	write("y.go", "package x\n// unstaged")
	write("new file.go", "package x")
	p, err := workspace.Scan(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := freezeGraph(t.Context(), p, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	write("y.go", "package x")
	got, err := p.Changes(t.Context(), "HEAD")
	if err != nil || !slices.Equal(got, []string{"new file.go", "x.go", "y.go"}) {
		t.Fatalf("changed: %q %v", got, err)
	}
	if err := os.Remove("z.go"); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--base=HEAD", "--base=missing", "--full"} {
		out, err := run(filepath.Join(t.TempDir(), "config.toml"), "affected", "--plan", flag, "--", "go", "test", "./...", "-run", "Test Two")
		if err != nil || !strings.Contains(out, "full suite") || !strings.Contains(out, `go test ./... -run "Test Two"`) {
			t.Fatalf("plan: %s %v", out, err)
		}
	}
}
