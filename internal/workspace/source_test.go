package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGitInventoryReplacement(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	dir := filepath.Join(root, "src")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"src/file", "deleted", "space name", ".env"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-f", ".")
	outside := filepath.Join(t.TempDir(), "other")
	if err := os.Rename(dir, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "deleted")); err != nil {
		t.Fatal(err)
	}
	p, err := Scan(t.Context(), root)
	if err != nil || !slices.Equal(p.Source.Files, []string{"space name", "src"}) {
		t.Fatalf("replacement: %+v, %v", p, err)
	}
}

func BenchmarkGitInventory(b *testing.B) {
	for _, ignored := range []int{0, 10000} {
		b.Run(fmt.Sprintf("ignored=%d", ignored), func(b *testing.B) {
			root := b.TempDir()
			var listed strings.Builder
			for i := range 1000 + ignored {
				name := fmt.Sprintf("src%02d/file%05d", i%50, i)
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0600); err != nil {
					b.Fatal(err)
				}
				if i < 1000 {
					listed.WriteString(name + "\x00")
				}
			}
			for b.Loop() {
				paths, err := gitFiles(b.Context(), root, listed.String(), nil)
				if err != nil || len(paths) != 1000 {
					b.Fatalf("files %d, err %v", len(paths), err)
				}
			}
		})
	}
}

func TestRefuseUnmarkedHome(t *testing.T) {
	home := t.TempDir()
	alias := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{home, alias} {
		t.Setenv("HOME", path)
		if _, err := Inspect(home); err == nil || !strings.Contains(err.Error(), "select a project directory") {
			t.Fatalf("HOME=%s: %v", path, err)
		}
	}
}

func TestPlainProject(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"app/main", ".env", "target/cache", "app/node_modules/package", "debug.log", "nova.toml"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "nova.toml"), []byte("[sync]\nexclude = ['*.log']"), 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := Scan(t.Context(), filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	m := project.Source
	if m.Dir != "app" || m.Git || !slices.Equal(m.Files, []string{"app/main", "nova.toml"}) {
		t.Fatalf("plain project: %+v", m)
	}
}

func TestUnbornRepository(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	dir := filepath.Join(root, "apps", "cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	project, err := Scan(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	m := project.Source
	if !m.Git || m.Head != "" || m.Dir != "apps/cli" || project.Dirty || project.Branch == "" {
		t.Fatalf("initial worktree: %+v", m)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "nova.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nested, err := Scan(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	sub := nested.Source
	if !sub.Git || sub.Dir != "cli" || sub.ID == m.ID || !nested.Dirty || !slices.Equal(sub.Files, []string{"nova.toml"}) {
		t.Fatalf("nested project: %+v", sub)
	}
}
