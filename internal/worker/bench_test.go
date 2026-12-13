package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/build"
)

func TestBenchmarkRounds(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source")
	if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, failure := range []bool{false, true} {
		b := &build.Benchmark{Probe: "echo v1", Edit: "source", Count: 2, TargetEnv: "TARGET"}
		req := Request{Bench: b, Argv: []string{"sh", "-ec", `if test -f "$TARGET/warm"; then wc -c < source >> log; else touch "$TARGET/warm"; echo cold >> log; fi`}}
		if failure {
			req.Argv[2] = `if [ "$(wc -c < source)" -gt 1 ]; then exit 42; fi`
		}
		req.Source.Files = []string{"source"}
		code, err := benchmark(t.Context(), root, req, &exec.Cmd{Dir: root})
		if err != nil || failure && code != 42 || !failure && code != 0 {
			t.Fatalf("%d: %v", code, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "a" {
			t.Fatalf("restored %q: %v", data, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "log"))
	if err != nil || strings.Join(strings.Fields(string(data)), " ") != "cold 1 2 cold 1 2" {
		t.Fatalf("%q: %v", data, err)
	}
}
