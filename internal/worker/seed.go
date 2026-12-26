package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const seedMarker = "cargo-seed-v1"

// Use the files actually synced, including uncommitted dependency changes.
// Cargo still validates the seeded cache and runs the requested command.
func cargoSeedKey(ctx context.Context, root string, req Request) string {
	if req.Source.Graph != nil && req.Source.CargoSeed != "" {
		// Only a task explicitly requesting a private compiler cache can
		// use this path. Its command and task ID are already in the scope.
		req.Source.Disposable, req.TrackWorkspace = false, true
	}
	m := req.Source
	if m.CargoSeed == "" || !m.Git || m.Head == "" || m.Disposable || req.Shared != nil ||
		m.CacheProbe != "" || req.Bench != nil || !req.TrackWorkspace {
		return ""
	}
	tools := toolIdentity(req)
	if tools == "" || !slices.Contains(m.Files, "Cargo.lock") || !slices.Contains(m.Files, "Cargo.toml") {
		return ""
	}
	// A seed must never satisfy a request to retrieve a missing output.
	outputs := req.Artifacts
	if m.Graph != nil {
		outputs = slices.Concat(outputs, m.Graph.Give)
	}
	for _, output := range outputs {
		path := strings.ToLower(filepath.Clean(output)) + "/"
		if path == "target/" || path == "target/debug/" || strings.HasPrefix(path, "target/debug/deps/") ||
			strings.HasPrefix(path, "target/debug/.fingerprint/") || strings.HasPrefix(path, "target/debug/incremental/") {
			return ""
		}
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer func() { _ = tree.Close() }()
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q %q %q\n", m.CargoSeed, m.Dir, tools)
	// A rustup shim can serve multiple toolchains. Include selectors and
	// flags even when two commands resolve to the same executable.
	for _, arg := range req.Argv[1:] {
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "+") {
			_, _ = fmt.Fprintf(h, "selector %q\n", arg)
		}
	}
	for _, key := range []string{"RUSTUP_TOOLCHAIN", "RUSTC", "RUSTFLAGS", "CARGO_ENCODED_RUSTFLAGS", "CARGO_BUILD_TARGET", "RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"} {
		value, set := os.LookupEnv(key)
		_, _ = fmt.Fprintf(h, "%s %t %q\n", key, set, value)
	}
	for _, name := range []string{"cargo", "rustc", "sccache"} {
		if path, err := exec.LookPath(name); err == nil {
			info, err := os.Stat(path)
			if err != nil {
				return ""
			}
			_, _ = fmt.Fprintf(h, "%s %q %d %d\n", name, path, info.Size(), info.ModTime().UnixNano())
		}
	}
	for _, path := range m.Files {
		switch path {
		case "Cargo.lock", ".cargo/config", ".cargo/config.toml", "rust-toolchain", "rust-toolchain.toml", "flake.nix", "flake.lock":
		default:
			if filepath.Base(path) != "Cargo.toml" {
				continue
			}
		}
		if !fs.ValidPath(path) || ctx.Err() != nil {
			return ""
		}
		info, err := tree.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return ""
		}
		f, err := tree.Open(path)
		if err != nil {
			return ""
		}
		_, _ = fmt.Fprintf(h, "%q %d\n", path, info.Size())
		_, err = io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func markCargoSeed(root, key string) {
	if !realDirs(root, "target", "debug", ".fingerprint") {
		return
	}
	path := filepath.Join(filepath.Dir(root), seedMarker)
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600); err == nil {
		_, _ = f.WriteString(key)
		_ = f.Close()
	}
}

func matchingSeed(dir, key string) (time.Time, bool) {
	path := filepath.Join(dir, seedMarker)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(key)) {
		return time.Time{}, false
	}
	data, err := os.ReadFile(path)
	return info.ModTime(), err == nil && string(data) == key
}

// Only seed a missing target. Never wait behind another build, copy bytes
// on a non-reflink filesystem, or publish a partial directory.
func seedCargo(ctx context.Context, root, key string, freeGiB int64) bool {
	target := filepath.Join(root, "target")
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		return false
	}
	base := filepath.Dir(filepath.Dir(root))
	entries, err := os.ReadDir(base)
	if err != nil {
		return false
	}
	type candidate struct {
		id   string
		last time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if ctx.Err() != nil {
			return false
		}
		if !entry.IsDir() || !replicaName.MatchString(entry.Name()) {
			continue
		}
		if last, ok := matchingSeed(filepath.Join(base, entry.Name()), key); ok {
			candidates = append(candidates, candidate{entry.Name(), last})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return b.last.Compare(a.last) })
	for _, c := range candidates {
		lock, err := lockReplica(base, c.id)
		if err != nil || lock == nil {
			continue
		}
		// The builder or storage collector could have won between scan and lock.
		dir := filepath.Join(base, c.id)
		if _, ok := matchingSeed(dir, key); !ok || !realDirs(dir, "src", "target", "debug") {
			_ = lock.Close()
			continue
		}
		defer func() { _ = lock.Close() }()
		src := filepath.Join(dir, "src", "target", "debug")
		return installSeed(ctx, root, src, freeGiB)
	}
	return false
}

func installSeed(ctx context.Context, root, src string, freeGiB int64) bool {
	stage, err := os.MkdirTemp(root, ".nova-seed-")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := cloneCargo(ctx, src, filepath.Join(stage, "debug"), filepath.Join(root, "Cargo.lock")); err != nil {
		return false
	}
	if freeGiB > 0 {
		if free, err := available(root); err != nil || free < freeGiB<<30 {
			return false
		}
	}
	return ctx.Err() == nil && os.Rename(stage, filepath.Join(root, "target")) == nil
}

// Store only the same allowlist as ordinary seeding, never an entire
// successful task directory. An optional cache must never delay another job.
func graphSeed(ctx context.Context, root, key string, freeGiB int64, save bool) bool {
	home, err := os.UserHomeDir()
	if err != nil || key == "" || ctx.Err() != nil {
		return false
	}
	dir := filepath.Join(home, ".nova", "workspaces", key)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false
	}
	lock, err := tryLock(filepath.Join(dir, "0.lock"))
	if err != nil || lock == nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	cache := filepath.Join(dir, "src")
	if !save {
		if _, err := os.Lstat(filepath.Join(root, "target")); !os.IsNotExist(err) || !realDirs(cache, "target", "debug") {
			return false
		}
		return installSeed(ctx, root, filepath.Join(cache, "target", "debug"), freeGiB)
	}
	if !realDirs(root, "target", "debug", ".fingerprint") {
		return false
	}
	tmp, err := os.MkdirTemp(dir, ".cache-")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := cloneCargo(ctx, filepath.Join(root, "target/debug"), filepath.Join(tmp, "target/debug"), filepath.Join(root, "Cargo.lock")); err != nil {
		return false
	}
	if freeGiB > 0 {
		if free, err := available(dir); err != nil || free < freeGiB<<30 {
			return false
		}
	}
	if ctx.Err() != nil || os.WriteFile(filepath.Join(dir, "files.json"), []byte("[]"), 0600) != nil || os.RemoveAll(cache) != nil {
		return false
	}
	return os.Rename(tmp, cache) == nil
}

func realDirs(root string, dirs ...string) bool {
	for _, dir := range dirs {
		root = filepath.Join(root, dir)
		if info, err := os.Lstat(root); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// rsync preserves mtimes: changed sources can look older than a donor's
// compilation. Never transfer fingerprints for workspace or path crates.
func externalCrates(lock string) (map[string]bool, error) {
	var deps struct {
		Package []struct{ Name, Source string }
	}
	data, err := os.ReadFile(lock)
	if err != nil {
		return nil, err
	}
	if err := toml.Unmarshal(data, &deps); err != nil {
		return nil, err
	}
	external := map[string]bool{}
	for _, pkg := range deps.Package {
		// A name shared with any path dependency is ambiguous.
		prev, exists := external[pkg.Name]
		external[pkg.Name] = (!exists || prev) && (strings.HasPrefix(pkg.Source, "registry+") || strings.HasPrefix(pkg.Source, "git+"))
	}
	return external, nil
}

var (
	cargoUnit    = regexp.MustCompile(`^(.+)-([0-9a-f]{16})$`)
	cargoLibrary = regexp.MustCompile(`^lib[^/]+-([0-9a-f]{16})\.(rlib|rmeta|so|dylib)$`)
	rustSession  = regexp.MustCompile(`^(s-[a-z0-9]+-[a-z0-9]+)-[a-z0-9]+$`)
)

func cloneCargo(ctx context.Context, src, dst, lock string) error {
	external, err := externalCrates(lock)
	if err != nil {
		return err
	}
	// WalkDir visits .fingerprint before deps in lexical order. Only take
	// libraries paired with a known external library fingerprint.
	libraries := map[string]bool{}
	cloned := false
	err = filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == src {
			return nil
		}
		rel := path[len(src)+1:]
		parts := strings.Split(rel, "/")
		if entry.IsDir() {
			return prepareCacheDir(dst, parts, external)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		name := entry.Name()
		switch {
		case parts[0] == ".fingerprint" && len(parts) == 3:
			if strings.HasPrefix(name, "lib-") {
				unit := cargoUnit.FindStringSubmatch(parts[1])
				libraries[unit[2]] = true
			} else if !strings.HasPrefix(name, "dep-lib-") && name != "invoked.timestamp" {
				return nil
			}
		case parts[0] == "deps" && len(parts) == 2:
			lib := cargoLibrary.FindStringSubmatch(name)
			if lib == nil || !libraries[lib[1]] {
				return nil
			}
			cloned = true
		case parts[0] == "incremental" && len(parts) == 4:
			switch filepath.Ext(name) {
			case ".bin", ".o", ".bc", ".rmeta", ".dwo":
				cloned = true
			default:
				return nil
			}
		default:
			return nil
		}
		return cloneFile(path, filepath.Join(dst, rel))
	})
	if err == nil && !cloned {
		return fs.ErrNotExist
	}
	return err
}

func prepareCacheDir(dst string, parts []string, external map[string]bool) error {
	switch parts[0] {
	case ".fingerprint":
		if len(parts) == 2 {
			unit := cargoUnit.FindStringSubmatch(parts[1])
			if unit == nil || !external[unit[1]] {
				return filepath.SkipDir
			}
		} else if len(parts) != 1 {
			return filepath.SkipDir
		}
	case "deps":
		if len(parts) != 1 {
			return filepath.SkipDir
		}
	case "incremental":
		if len(parts) > 3 {
			return filepath.SkipDir
		}
		if len(parts) == 3 {
			// rustc only loads finalized sessions with a lock file. Give
			// each one a private empty lock, independent of the donor.
			session := rustSession.FindStringSubmatch(parts[2])
			if session == nil || strings.HasSuffix(parts[2], "-working") {
				return filepath.SkipDir
			}
			lock := filepath.Join(dst, parts[0], parts[1], session[1]+".lock")
			if err := os.WriteFile(lock, nil, 0600); err != nil {
				return err
			}
		}
	default:
		return filepath.SkipDir
	}
	return os.MkdirAll(filepath.Join(dst, filepath.Join(parts...)), 0700)
}
