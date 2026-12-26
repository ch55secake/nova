package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/workspace"
)

func TestCargoSeedCompatibility(t *testing.T) {
	root := t.TempDir()
	req := Request{TrackWorkspace: true, Argv: []string{"sh"}, Source: workspace.Manifest{
		CargoSeed: "repo", Git: true, Head: "first", Dir: ".",
		Files: []string{"Cargo.lock", "Cargo.toml", "lib/Cargo.toml", "flake.lock", "lib/src.rs"},
	}}
	write := func(path, data string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range req.Source.Files {
		write(name, "a")
	}
	key := cargoSeedKey(t.Context(), root, req)
	req.Source.Head = "second"
	write("lib/src.rs", "b")
	if key == "" || cargoSeedKey(t.Context(), root, req) != key {
		t.Fatal("a source edit prevented cache reuse")
	}
	t.Run("toolchain", func(t *testing.T) {
		next := req
		next.Argv = []string{"sh", "+nightly", "check"}
		if cargoSeedKey(t.Context(), root, next) == key {
			t.Fatal("ignored toolchain selector")
		}
		t.Setenv("RUSTFLAGS", "-C opt-level=1")
		if cargoSeedKey(t.Context(), root, req) == key {
			t.Fatal("ignored compiler flags")
		}
	})
	for _, name := range []string{"Cargo.lock", "lib/Cargo.toml", "flake.lock"} {
		write(name, "b")
		if cargoSeedKey(t.Context(), root, req) == key {
			t.Errorf("reused a seed after changing %s", name)
		}
		write(name, "a")
	}
	req.Source.CargoSeed = "clone"
	if cargoSeedKey(t.Context(), root, req) == key {
		t.Fatal("shared a key across clones")
	}
	req.Source.CargoSeed = "repo"
	req.Artifacts = []string{"target/debug/deps"}
	if cargoSeedKey(t.Context(), root, req) != "" {
		t.Fatal("seed could supply a requested artifact")
	}
	req.Artifacts = nil
	req.Source.Disposable = true
	if cargoSeedKey(t.Context(), root, req) != "" {
		t.Fatal("seeded a disposable build")
	}
}

func TestCargoSeedFromIdleReplica(t *testing.T) {
	base := t.TempDir()
	id := strings.Repeat("a", 64)
	donor := filepath.Join(base, id+"-1", "src")
	root := filepath.Join(base, strings.Repeat("b", 64), "src")
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{donor, root} {
		write(filepath.Join(dir, "Cargo.toml"), "")
		write(filepath.Join(dir, "Cargo.lock"), `
[[package]]
name = "ext"
source = "registry+example"
[[package]]
name = "local"
[[package]]
name = "local"
source = "git+example"
`)
	}
	const (
		lib     = "deps/libext-0123456789abcdef.rlib"
		fp      = ".fingerprint/ext-0123456789abcdef/lib-ext"
		session = "incremental/local-x/s-abc-def-ghi/"
	)
	skip := []string{
		"app", "build/ext/out/file", ".cargo-lock", "deps/app-0123456789abcdef",
		".fingerprint/local-1111111111111111/lib-local", "deps/liblocal-1111111111111111.rlib",
		"incremental/local-x/s-abc-xyz-working/unfinished.o",
	}
	debug := filepath.Join(donor, "target/debug")
	for _, name := range append([]string{lib, fp, session + "dep-graph.bin"}, skip...) {
		write(filepath.Join(debug, name), "cached")
	}
	if err := os.Symlink(filepath.Join(debug, "app"), filepath.Join(debug, session, "link.o")); err != nil {
		t.Fatal(err)
	}
	req := Request{TrackWorkspace: true, Argv: []string{"sh", "-c", "exit 0"}, Source: workspace.Manifest{
		CargoSeed: "repo", Git: true, Head: "first", Dir: ".", Files: []string{"Cargo.lock", "Cargo.toml"},
	}}
	key := cargoSeedKey(t.Context(), root, req)
	run := func(dir string, status int) bool {
		t.Helper()
		seeded, code := false, -1
		cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
		cmd.Dir = dir
		err := runAction(t.Context(), cmd, dir, req, func(e Event) error {
			switch e.Type {
			case "diagnostic":
				seeded = strings.Contains(string(e.Data), "seeded Cargo")
			case "exit":
				code = e.Code
			}
			return nil
		}, time.Now())
		if err != nil || code != status {
			t.Fatalf("command: status %d, %v", code, err)
		}
		return seeded
	}
	if run(donor, 0) {
		t.Fatal("replaced an existing target")
	}
	if err := os.Mkdir(filepath.Join(base, id), 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := tryLock(filepath.Join(base, id, "1.lock"))
	if err != nil || lock == nil {
		t.Fatal("hold replica", err)
	}
	if seedCargo(t.Context(), root, key, 0) {
		t.Fatal("cloned an active replica")
	}
	_ = lock.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if seedCargo(ctx, root, key, 0) || seedCargo(t.Context(), root, key, 1<<32) {
		t.Fatal("published a cancelled or low-space seed")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 2 {
		t.Fatalf("partial seed left behind: %v, %v", entries, err)
	}
	req.Argv[2] = "exit 42"
	seeded := run(root, 42)
	if _, err := os.Lstat(filepath.Join(filepath.Dir(root), seedMarker)); !os.IsNotExist(err) {
		t.Fatal("advertised a failed build")
	}
	if err := cloneFile(filepath.Join(debug, lib), filepath.Join(base, "probe")); err != nil {
		unsupported := errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOTTY) || errors.Is(err, syscall.EINVAL)
		if seeded || !unsupported {
			t.Fatalf("unexpected clone result: seeded=%t, error=%v", seeded, err)
		}
		if _, err := os.Lstat(filepath.Join(root, "target")); !os.IsNotExist(err) {
			t.Fatal("published a seed without copy-on-write support")
		}
		return
	}
	if !seeded || seedCargo(t.Context(), root, key, 0) {
		t.Fatal("expected to seed a fresh target exactly once")
	}
	t.Run("private graph cache", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		fresh := t.TempDir()
		data, err := os.ReadFile(filepath.Join(donor, "Cargo.lock"))
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(fresh, "Cargo.lock"), string(data))
		if !graphSeed(t.Context(), donor, key, 0, true) || graphSeed(t.Context(), fresh, id, 0, false) || !graphSeed(t.Context(), fresh, key, 0, false) {
			t.Fatal("expected a hit only for the matching graph key")
		}
		if data, err := os.ReadFile(filepath.Join(fresh, "target/debug", lib)); err != nil || string(data) != "cached" {
			t.Fatalf("missing library %q: %v", data, err)
		}
		for _, name := range skip {
			if _, err := os.Lstat(filepath.Join(fresh, "target/debug", name)); !os.IsNotExist(err) {
				t.Errorf("unexpected cache file %q", name)
			}
		}
	})
	dst := filepath.Join(root, "target/debug")
	for _, name := range []string{lib, fp, session + "dep-graph.bin", "incremental/local-x/s-abc-def.lock"} {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Error(err)
		}
	}
	for _, name := range append(skip, session+"link.o") {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected seed file %s", name)
		}
	}
	write(filepath.Join(dst, lib), "changed")
	if data, err := os.ReadFile(filepath.Join(debug, lib)); err != nil || string(data) != "cached" {
		t.Fatal("modifying the seed affected the donor")
	}
}
