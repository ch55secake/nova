package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/workspace"
)

// Include the frozen inventory, Git comparison, metadata probe and native
// runner. The full and affected commands must both execute the changed case.
func BenchmarkAffectedFeedback(b *testing.B) {
	if _, err := exec.LookPath("python3"); err != nil {
		b.Skip("python3 unavailable")
	}
	cfg := benchmarkBuilder(b)
	git := func(args ...string) {
		b.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			b.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	write := func(name, text string) {
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			b.Fatal(err)
		}
	}
	git("init", "-q")
	const test = `import unittest, time
import lib%02d as lib
class Example(unittest.TestCase):
    def test_value(self):
        time.sleep(0.05)
        self.assertTrue(lib.value)
        print(lib.value)
`
	for i := range 12 {
		write(fmt.Sprintf("lib%02d.py", i), "value = 'before'\n")
		write(fmt.Sprintf("test_%02d.py", i), fmt.Sprintf(test, i))
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "base")
	write("lib03.py", "value = 'changed'\n")
	for _, mode := range []string{"full", "affected"} {
		b.Run(mode, func(b *testing.B) {
			args := []string{"affected"}
			count := "Ran 1 test in"
			if mode == "full" {
				args = append(args, "--full")
				count = "Ran 12 tests in"
			}
			args = append(args, "--", "python3", "-m", "unittest", "discover", "-s", ".", "-p", "test_*.py")
			for b.Loop() {
				out, err := run(cfg, args...)
				if err != nil || !strings.Contains(out, count) || !strings.Contains(out, "changed\n") {
					b.Fatalf("%v: %s", err, out)
				}
			}
		})
	}
}

func TestAffectedSnapshot(t *testing.T) {
	home, _ := testHome(t)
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
	for _, tc := range []struct{ flag, reason string }{
		{"--base=HEAD", "deleted, renamed or excluded base files"},
		{"--base=missing", "git rev-parse:"},
		{"--full", "requested"},
	} {
		out, err := run(filepath.Join(home, "config.toml"), "affected", "--plan", tc.flag, "--", "go", "test", "./...", "-run", "Test Two")
		if err != nil || !strings.Contains(out, "full suite ("+tc.reason) || !strings.Contains(out, `go test ./... -run "Test Two"`) {
			t.Fatalf("plan %s: %s %v", tc.flag, out, err)
		}
	}
}
