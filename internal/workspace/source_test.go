package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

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
