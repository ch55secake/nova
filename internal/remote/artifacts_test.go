package remote

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestCancelWaitingForArtifactDestination(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	first, err := lockDestination(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	s := session{req: worker.Request{Artifacts: []string{"target/bundle"}}}
	err = s.retrieveInto(ctx, &build.Run{Root: dir}, dir, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second writer did not wait for the first: %v", err)
	}
}

func testArtifacts(t *testing.T, client SSH, d Deployment) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	src := workspace.Manifest{ID: strings.Repeat("c", 64), Dir: "subdir"}
	var result build.Run
	var diag bytes.Buffer
	client.Stderr = &diag
	run := func(script string, outputs ...string) (int, error) {
		t.Helper()
		req := worker.Request{
			Protocol: worker.Protocol, Source: src, MaxJobs: 1,
			Argv: []string{"sh", "-ec", "cd ..\n" + script}, Artifacts: outputs,
		}
		var stdout, stderr bytes.Buffer
		diag.Reset()
		result = build.Run{Started: time.Now(), Root: root}
		code, err := client.schedule(ctx, d, req, &result, Streams{&stdout, &stderr}, nil)
		if stdout.Len() != 0 || stderr.Len() != 0 || diag.Len() != 0 {
			t.Logf("stdout: %q, stderr: %q, diagnostics: %q", stdout.String(), stderr.String(), diag.String())
		}
		return code, err
	}
	checkFile := func(name, want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(got) != want {
			t.Fatalf("%q: got %q, %v, want %q", name, got, err, want)
		}
	}

	bundle := "target/Test App.app"
	code, err := run(`
		mkdir -p 'target/Test App.app/bin'
		printf app > 'target/Test App.app/bin/test'
		chmod +x 'target/Test App.app/bin/test'
		ln -s bin/test 'target/Test App.app/current'
		printf selected > target/out
		printf other > target/other
	`, bundle, "target/out")
	if err != nil || code != 0 {
		t.Fatalf("retrieve: %d, %v", code, err)
	}
	if result.Download.Files != 2 || result.Download.Bytes != 11 || len(result.Artifacts) != 2 ||
		result.Artifacts[0].Size != 3 || result.Artifacts[1].Size != 8 {
		t.Fatalf("download: %+v, artifacts: %+v", result.Download, result.Artifacts)
	}
	checkFile("target/out", "selected")
	checkFile(bundle+"/current", "app")
	if target, err := os.Readlink(filepath.Join(root, bundle, "current")); err != nil || target != "bin/test" {
		t.Fatalf("symlink: %q, %v", target, err)
	}
	if info, err := os.Stat(filepath.Join(root, bundle, "bin/test")); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("expected executable: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(root, "target/other")); !os.IsNotExist(err) {
		t.Fatal("retrieved an unrequested file")
	}
	localOnly := filepath.Join(root, bundle, "local")
	if err := os.WriteFile(localOnly, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := run(`printf new > 'target/Test App.app/bin/test'`, bundle, "target/out"); err != nil || code != 0 {
		t.Fatalf("update bundle: %d, %v", code, err)
	}
	checkFile(bundle+"/local", "keep")
	checkFile(bundle+"/current", "new")
	if code, err := run("printf changed > target/out; exit 37", "target/out"); err != nil || code != 37 {
		t.Fatalf("failed command: %d, %v", code, err)
	}
	checkFile("target/out", "selected")
	if _, err := run("true", "target/out", "missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing output: %v", err)
	}
	if result.Status != build.Retrieving || result.ExitCode == nil || *result.ExitCode != 0 || len(result.Artifacts) > 0 {
		t.Fatalf("missing artifact: %+v", result)
	}
	checkFile("target/out", "selected")

	t.Run("interrupted transfer", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rsync"), []byte("#!/bin/sh\nexit 23\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		if _, err := run("true", "target/out"); err == nil || !strings.Contains(err.Error(), "exit status 23") {
			t.Fatalf("expected transfer failure: %v", err)
		}
		checkFile("target/out", "selected")
	})
	if code, err := run("true", "target/out"); err != nil || code != 0 {
		t.Fatalf("retry: %d, %v", code, err)
	}
	checkFile("target/out", "changed")
	rejected := errors.New("unexpected binary architecture")
	client.VerifyArtifact = func(_ *os.Root, _ string) error { return rejected }
	if _, err := run("printf invalid > target/out", "target/out"); !errors.Is(err, rejected) {
		t.Fatalf("artifact verification: %v", err)
	}
	client.VerifyArtifact = nil
	checkFile("target/out", "changed")

	t.Run("incremental binary", func(t *testing.T) {
		const path = "target/large binary"
		const size = 8 << 20
		const setup = `dd if=/dev/zero of='target/large binary' bs=1048576 count=8 2>/dev/null
			chmod 755 'target/large binary'
			touch -t 202501010000 'target/large binary'`
		if code, err := run(setup, path); err != nil || code != 0 || result.Download.Bytes != size {
			t.Fatalf("first download: %d, %v, %+v", code, err, result.Download)
		}
		file := filepath.Join(root, path)
		// Change one byte, preserving both size and mtime.
		const edit = `printf x | dd of='target/large binary' bs=1 seek=4194304 conv=notrunc 2>/dev/null
			touch -t 202501010000 'target/large binary'`
		client.VerifyArtifact = func(*os.Root, string) error { return rejected }
		if _, err := run(edit, path); !errors.Is(err, rejected) {
			t.Fatalf("accepted rejected binary: %v", err)
		}
		client.VerifyArtifact = nil
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, make([]byte, size)) {
			t.Fatal("failed verification modified the installed binary", err)
		}
		if code, err := run("true", path); err != nil || code != 0 {
			t.Fatalf("delta download: %d, %v", code, err)
		}
		want := make([]byte, size)
		want[size/2] = 'x'
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
			t.Fatal("incorrect reconstruction", err)
		}
		if result.Download.Files != 1 || result.Download.Bytes <= 0 || result.Download.Bytes >= size/2 {
			t.Fatalf("expected block reuse, got %+v", result.Download)
		}
		if info, err := os.Stat(file); err != nil || info.Mode()&0o111 == 0 || result.Artifacts[0].Size != size {
			t.Fatalf("binary metadata: %v, %v", info, err)
		}
		if code, err := run("true", path); err != nil || code != 0 || result.Download != (build.Transfer{}) {
			t.Fatalf("warm download: %d, %v, %+v", code, err, result.Download)
		}
	})

	if _, err := run("ln -s .. outside", "outside/files.json"); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("expected remote symlink rejection, got %v", err)
	}
	if _, err := run("mkdir bundle; ln -s ../../files.json bundle/out", "bundle"); err == nil {
		t.Fatal("accepted escaping bundle link")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "local")); err != nil {
		t.Fatal(err)
	}
	if _, err := run("mkdir local; touch local/file", "local/file"); err == nil {
		t.Fatal("accepted local symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "file")); !os.IsNotExist(err) {
		t.Fatal("output escaped the project")
	}

	src.CacheProbe = "echo v1"
	code, err = run(`printf ok > out; mv "$HOME/.nova/artifacts-v1" "$HOME/retired"`, "out")
	if err != nil || code != 0 || !strings.Contains(diag.String(), "could not cache artifact") {
		t.Fatalf("cache publication failure: %d, %v, %s", code, err, diag.String())
	}
	checkFile("out", "ok")
}
