package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func TestRustDefaults(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Cargo.toml", "")
	cmd := &cobra.Command{}
	rustFlags(cmd)
	policy := func(args string) rustPolicy {
		p, err := workspace.Inspect(root)
		if err != nil {
			t.Fatal(err)
		}
		return (runOptions{}).rustCache(cmd, p, strings.Fields(args))
	}
	if policy("cargo test").seed {
		t.Fatal("missing lockfile")
	}
	write("Cargo.lock", "")
	for _, args := range []string{"cargo +stable check --locked", "cargo test --workspace -- --test-threads=4", "nix develop -c make check"} {
		if got := policy(args); !got.wrapper || !got.seed || !got.automatic {
			t.Errorf("%s: %+v", args, got)
		}
	}
	for _, args := range []string{"cargo clean", "cargo test --target-dir=elsewhere", "cargo build --release", "make clean", "sh -c cargo", "python test.py"} {
		if got := policy(args); got.wrapper || got.seed {
			t.Errorf("%s: %+v", args, got)
		}
	}
	t.Run("affected runner", func(t *testing.T) {
		p, err := workspace.Inspect(root)
		if err != nil {
			t.Fatal(err)
		}
		p.Source.Snapshot, p.Root = root, t.TempDir()
		opts := runOptions{snapshot: p}
		args := strings.Fields("cargo test --locked -p app")
		if got := opts.rustCache(cmd, p, args); !got.seed || !got.automatic {
			t.Fatalf("lost frozen cache inputs: %+v", got)
		}
		p.Source.Disposable = true
		if got := opts.rustCache(cmd, p, args); got.seed || got.wrapper {
			t.Fatal("enabled automatic cache in a private task")
		}
	})
	write("nova.toml", "[cache]\nsccache=false\ncargo_seed=false\n")
	if got := policy("make check"); got.seed || got.wrapper {
		t.Fatal("ignored project opt-out")
	}
	if err := cmd.Flags().Set("cargo-seed", "true"); err != nil {
		t.Fatal(err)
	}
	if got := policy("make check"); !got.seed || got.wrapper {
		t.Fatal("ignored independent override")
	}
}
