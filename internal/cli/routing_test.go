package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/workspace"
)

func TestRoutingAcrossWorktrees(t *testing.T) {
	home, _ := testHome(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := filepath.Join(home, "main checkout")
	older := filepath.Join(home, "older")
	detached := filepath.Join(home, "detached")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = home
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	check := func(dir, want string, args ...string) {
		t.Helper()
		t.Chdir(dir)
		got, err := run(filepath.Join(home, "config.toml"), append([]string{"routing"}, args...)...)
		if err != nil || !strings.Contains(got, want) {
			t.Fatalf("%s %v: %q, %v; want %q", dir, args, got, err, want)
		}
	}
	git("init", "-q", repo)
	git("-C", repo, "-c", "user.email=test@example.org", "-c", "user.name=Test", "commit", "--allow-empty", "-qm", "base")
	git("-C", repo, "worktree", "add", "-qb", "old", older)
	if err := os.WriteFile(filepath.Join(repo, "nova.toml"), []byte("[cache]\nsccache = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("-C", repo, "add", "nova.toml")
	git("-C", repo, "-c", "user.email=test@example.org", "-c", "user.name=Test", "commit", "-qm", "config")
	check(older, "disabled (no opt-in)", "status")
	if out, err := run(filepath.Join(home, "config.toml"), "routing", "status", "-q"); out != "" || !errors.Is(err, ExitCode(1)) {
		t.Fatalf("quiet disabled: %q, %v", out, err)
	}
	check(repo, "Repository opt-in: enabled", "enable")
	sub := filepath.Join(older, "sub dir")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	check(sub, "enabled (repository opt-in)", "status")
	if out, err := run(filepath.Join(home, "config.toml"), "routing", "status", "-q"); out != "" || err != nil {
		t.Fatalf("quiet enabled: %q, %v", out, err)
	}
	git("-C", repo, "worktree", "add", "-q", "--detach", detached, "HEAD~1")
	check(detached, "enabled (repository opt-in)", "status")
	mainProject, err := workspace.Scan(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	oldProject, err := workspace.Scan(t.Context(), older)
	if err != nil {
		t.Fatal(err)
	}
	if oldProject.Source.ID == mainProject.Source.ID || oldProject.Source.Sccache || !mainProject.Source.Sccache {
		t.Fatal("workspace identity or branch configuration leaked")
	}
	scope := mainProject.CargoSeedScope()
	if scope == "" || oldProject.CargoSeedScope() != scope {
		t.Fatal("linked worktrees have different Cargo seed scopes")
	}
	check(repo, "disabled (worktree opt-out)", "disable", "--worktree")
	check(older, "enabled (repository opt-in)", "status")
	check(repo, "enabled (nova.toml)", "enable", "--worktree")
	nested := filepath.Join(older, "nested")
	git("init", "-q", nested)
	check(nested, "disabled (no opt-in)", "status")
	clone := filepath.Join(home, "clone")
	git("clone", "-qb", "old", repo, clone)
	check(clone, "disabled (no opt-in)", "status")
	other, err := workspace.Scan(t.Context(), clone)
	if err != nil || other.CargoSeedScope() == scope {
		t.Fatalf("separate clone shared Cargo seed scope: %v", err)
	}
	export := func(dir, want string, args ...string) {
		t.Helper()
		t.Chdir(dir)
		got, err := run(filepath.Join(home, "config.toml"), append([]string{"history", "export"}, args...)...)
		if err != nil || !strings.Contains(got, want) {
			t.Fatalf("%v: %q, %v", args, got, err)
		}
	}
	export(repo, "disabled", "status")
	export(repo, "demo", "enable", "--as", "demo")
	export(older, "demo", "status")
	export(clone, "disabled", "status")
	if oldProject.RepositoryID == "" || oldProject.RepositoryID != mainProject.RepositoryID {
		t.Fatal("worktrees do not share export identity")
	}
	export(detached, "disabled", "disable")
	export(repo, "disabled", "status")
	export(home, "Global automatic export: true (include builders: false)", "enable", "--global")
	export(older, "disabled", "status")
	export(clone, "Automatic export: clone", "status")
	export(repo, "Global default", "inherit")
	export(detached, "Automatic export: repo-", "status")
	export(home, "Global automatic export: false (include builders: false)", "disable", "--global")
	export(older, "disabled", "status")
	git("-C", repo, "worktree", "remove", detached)
	check(sub, "disabled (no opt-in)", "disable")
	check(repo, "enabled (nova.toml)", "status")
}
