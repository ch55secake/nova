package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestSharedIdentity(t *testing.T) {
	root := t.TempDir()
	policy := &config.SharedCache{Identity: filepath.Join(t.TempDir(), "probe"), Path: t.TempDir(), Namespace: "ns", EntryMiB: 1, MaxMiB: 2}
	if err := os.Mkdir(filepath.Join(policy.Path, "nova-v1-ns"), 0700); err != nil {
		t.Fatal(err)
	}
	req := Request{Shared: policy, Argv: []string{"build"}, Artifacts: []string{"out"}, Source: workspace.Manifest{Disposable: true, Files: []string{"src"}}}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "src"), "input")
	write(filepath.Join(root, "out"), "output")
	check := func(json, want string) *artifactCache {
		t.Helper()
		write(policy.Identity, "#!/bin/sh\necho '"+json+"'\n")
		var event Event
		c := lookupShared(t.Context(), exec.Command("true"), root, req, &event)
		if c != nil {
			t.Cleanup(func() { _ = c.tree.Close() })
		}
		if event.Shared.Status != want || (event.CacheHit == nil) != (want == "bypass") {
			t.Fatalf("%s: %+v", json, event)
		}
		return c
	}
	const full = `{"toolchain":"compiler","target":"native","flags":"default","environment":"env1","dependencies":"lock1"}`
	check(full, "miss").publish()
	check(full, "hit")
	for _, value := range []string{"compiler", "native", "default", "env1", "lock1"} {
		check(strings.Replace(full, value, "", 1), "bypass")
		check(strings.Replace(full, value, "changed", 1), "miss")
	}
	req.Argv = append(req.Argv, "--release")
	check(full, "miss")
	req.Argv = req.Argv[:1]
	policy.Namespace = "other"
	check(full, "miss")
	policy.Namespace = "ns"
	write(filepath.Join(root, "src"), "edited")
	check(full, "miss")
	if err := os.Symlink("src", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	req.Source.Files = []string{"link"}
	check(full, "bypass")
	req.Source.Files = []string{"out"}
	check(full, "bypass")
	req.Source.Files = nil
	policy.Path = filepath.Join(root, "absent", "mount")
	check(full, "miss").publish()
}

func TestSharedStorage(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	write := func(value string) {
		if err := root.WriteFile("out", []byte(value), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("123456")
	c := artifactCache{tree: root, dir: dir, action: strings.Repeat("a", 64), path: "out", limit: 6, budget: 10, stats: &build.SharedResult{}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			writer := c
			writer.stats = &build.SharedResult{}
			writer.publish()
		})
	}
	wg.Wait()
	if !c.loadShared() {
		t.Fatal("no intact publication")
	}
	paths, err := filepath.Glob(filepath.Join(dir, c.action+"-*"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	if err := os.WriteFile(paths[0], []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	write("keep")
	if c.loadShared() {
		t.Fatal("corrupt hit")
	}
	if b, _ := root.ReadFile("out"); string(b) != "keep" {
		t.Fatal("replaced destination")
	}
	write("123456")
	c.publish()
	next := c
	next.action = strings.Repeat("b", 64)
	next.publish()
	if c.loadShared() || !next.loadShared() {
		t.Fatal("wrong eviction")
	}
	write("oversized")
	c.publish()
	if c.loadShared() || !next.loadShared() {
		t.Fatal("oversized entry displaced valid data")
	}
}
