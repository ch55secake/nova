package remote

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

// Start a second build while the first worker is holding its outputs.
// Both commands write to the same relative path from different local edits.
func testOverlappingBuilds(t *testing.T, client SSH, d Deployment) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	const artifact = "target/output"
	buildEdit := func(r *build.Run, edit string) error {
		if err := os.WriteFile(filepath.Join(dir, "input"), []byte(edit), 0o600); err != nil {
			return err
		}
		p, err := workspace.Scan(ctx, dir)
		if err != nil {
			return err
		}
		req := worker.Request{
			Protocol: worker.Protocol, MaxJobs: 2, Source: p.Source, Artifacts: []string{artifact},
			Argv: []string{"sh", "-ec", `test -d .git; mkdir -p target; cp input target/output`},
		}
		r.Root, r.Started = p.Root, time.Now()
		var out bytes.Buffer
		client.Stderr = &out
		if code, err := client.schedule(ctx, d, req, r, Streams{&out, &out}, nil); err != nil || code != 0 {
			return fmt.Errorf("build %s: status %d, %v: %s", edit, code, err, out.String())
		}
		got, err := os.ReadFile(filepath.Join(dir, artifact))
		if err != nil || string(got) != edit {
			return fmt.Errorf("build %s returned %q: %v", edit, got, err)
		}
		return nil
	}
	var first, second, next build.Run
	first.OnPhase = func(r *build.Run) error {
		if r.Status == build.Retrieving {
			return buildEdit(&second, "second")
		}
		return nil
	}
	if err := buildEdit(&first, "first"); err != nil {
		t.Fatal(err)
	}
	if first.RemoteRoot == second.RemoteRoot || first.Workspace == second.Workspace || second.MaxJobs != 2 {
		t.Fatalf("expected distinct reservations: %+v, %+v", first, second)
	}
	if err := buildEdit(&next, "next"); err != nil {
		t.Fatal(err)
	}
	if next.RemoteRoot != first.RemoteRoot {
		t.Fatal("did not reuse primary workspace")
	}
}

// Run real Git and rsync against the local SSH stand-in, including a second
// invocation against a warm workspace and a separate linked worktree.
func testWorkingTree(t *testing.T, client SSH, d Deployment) {
	dir := t.TempDir()
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	var result build.Run
	run := func(cwd, script string) string {
		t.Helper()
		project, err := workspace.Scan(t.Context(), cwd)
		if err != nil {
			t.Fatal(err)
		}
		req := worker.Request{
			Protocol: worker.Protocol, MaxJobs: 1, Source: project.Source,
			Argv: []string{"sh", "-ec", script},
		}
		var out, stderr bytes.Buffer
		client.Stderr = &stderr
		result = build.Run{Started: time.Now(), Root: project.Root}
		code, err := client.schedule(t.Context(), d, req, &result, Streams{&out, &stderr}, nil)
		if err != nil || code != 0 {
			t.Fatalf("run %q: %v, status %d, stderr: %s", script, err, code, stderr.String())
		}
		return strings.TrimSpace(out.String())
	}
	git("init", "-q")
	git("config", "user.name", "Nova")
	git("config", "user.email", "test@example.org")
	write("input", "one")
	write(".gitignore", "ignored\n")
	git("add", ".")
	git("commit", "-qm", "test: create local revision")
	first := git("rev-parse", "HEAD")
	write("ignored", "private")
	write("nova.toml", "[sync]\nexclude = ['private-*']\n")
	write("private-file", "private")
	write("input", "two")
	git("add", "input")
	write("input", "new")
	write("space name", "untracked")
	if err := os.Symlink("input", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got := run(dir, `
		test -x input && test -L link || exit 1
		test "$(cat link)" = new
		test "$(cat 'space name')" = untracked
		test ! -e ignored
		test ! -e private-file
		mkdir target
		echo warm > target/cache
		git rev-parse HEAD
	`); got != first {
		t.Fatalf("remote HEAD %q, want %q", got, first)
	}
	if result.Upload.Files != 4 || result.Upload.Bytes == 0 {
		t.Fatalf("cold upload: %+v", result.Upload)
	}

	// Keep both mtime and size unchanged while changing the file's content.
	input := filepath.Join(dir, "input")
	stat, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	write("input", "now")
	if err := os.Chtimes(input, time.Now(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "space name"), filepath.Join(dir, "renamed")); err != nil {
		t.Fatal(err)
	}
	run(dir, `
		test "$(cat input)" = now
		test ! -e "space name"
		test -e renamed
		test "$(cat target/cache)" = warm
	`)
	git("commit", "-qm", "test: advance unpublished HEAD")
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	if got := run(dir, `test ! -e input; git rev-parse HEAD`); got != git("rev-parse", "HEAD") {
		t.Fatalf("remote revision did not advance: %s", got)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	git("worktree", "add", "--detach", linked, first)
	run(linked, `
		test -d .git
		test ! -e target/cache
		test "$(cat input)" = one
	`)
	run(dir, `test -f target/cache; test ! -e input`)
	if result.Upload != (build.Transfer{}) {
		t.Fatalf("unchanged upload: %+v", result.Upload)
	}

	// A failure after reservation must not execute stale source or leave a
	// lock that blocks the next invocation.
	t.Run("failed upload", func(t *testing.T) {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "rsync"), []byte("#!/bin/sh\nexit 23\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		project, err := workspace.Scan(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		req := worker.Request{
			Protocol: worker.Protocol, MaxJobs: 1, Source: project.Source,
			Argv: []string{"touch", "target/should-not-run"},
		}
		r := &build.Run{Started: time.Now(), Root: project.Root}
		if _, err := client.schedule(t.Context(), d, req, r, Streams{&bytes.Buffer{}, client.Stderr}, nil); err == nil || !strings.Contains(err.Error(), "exit status 23") {
			t.Fatalf("expected rsync failure, got %v", err)
		}
		if r.Status != build.Syncing || r.ExitCode != nil {
			t.Fatalf("failed upload: %+v", r)
		}
	})
	run(dir, `test ! -e target/should-not-run`)
}
