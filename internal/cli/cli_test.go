package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(path string, args ...string) (string, error) {
	cmd := New("1.2.3")
	cmd.SetArgs(append([]string{"--config", path}, args...))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}

func TestBuilderLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nova", "config.toml")
	check := func(want string, args ...string) {
		t.Helper()
		got, err := run(path, args...)
		if err != nil || !strings.Contains(got, want) {
			t.Fatalf("%v: got %q, %v; want %q", args, got, err, want)
		}
	}
	check("Registered", "builders", "add", "rake", "--host", "linux-box", "--max-jobs", "1")
	check("Registered", "builders", "add", "aegis", "--fallback", "rake")
	check("  aegis\taegis\n* rake\tlinux-box", "builders", "list")
	check("Max jobs: auto", "builders", "show", "aegis")
	check("Max jobs: 1", "builders", "show", "rake")
	check("", "builders", "set", "rake", "--max-jobs", "4")
	check("Host: linux-box\nMax jobs: 4\nDefault: true", "builders", "show", "rake")
	check("", "builders", "set", "rake", "--fallback", "aegis")
	check("Max jobs: 4\nDefault: true\nFallback: aegis", "builders", "show", "rake")
	check("Default: false\nFallback: rake", "builders", "show", "aegis")
	check("", "builders", "set", "rake", "--max-jobs", "auto")
	check("Host: linux-box\nMax jobs: auto\nDefault: true\nFallback: aegis", "builders", "show", "rake")
	if _, err := run(path, "builders", "remove", "aegis"); err == nil {
		t.Fatal("removed a builder in use as a fallback")
	}
	check("", "builders", "set", "rake", "--fallback=")
	check("", "builders", "default", "aegis")
	check("* aegis", "builders", "list")
	check("", "builders", "remove", "aegis")
	if _, err := run(path, "doctor"); err == nil || !strings.Contains(err.Error(), "no default") {
		t.Fatalf("expected no automatic fallback, got %v", err)
	}
}

func TestRejectInvalidChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := run(path, "builders", "add", "aegis"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "aegis", "--host", "other"},
		{"add", "other", "--host=-oProxyCommand=bad"},
		{"add", "other", "--host", "GT3RS.local"},
		{"add", "other", "--max-jobs", "0"},
		{"set", "unknown", "--max-jobs", "2"},
		{"set", "aegis"},
		{"set", "aegis", "--max-jobs", "0"},
		{"set", "aegis", "--max-jobs", "-1"},
		{"set", "aegis", "--max-jobs", "lots"},
		{"set", "aegis", "--fallback", "unknown"},
		{"set", "aegis", "--fallback", "aegis"},
		{"add", "mirror", "--host", "aegis", "--fallback", "aegis"},
		{"default", "unknown"},
	} {
		if _, err := run(path, append([]string{"builders"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if got, err := run(path, "builders", "list"); err != nil || got != "* aegis\taegis\n" {
		t.Fatalf("unexpected config: %q, %v", got, err)
	}
}

func TestDoctor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	// Run the actual diagnostic script against a minimal remote PATH.
	for name, script := range map[string]string{
		"ssh": `test "$7" = linux-box || exit 255
exec /bin/sh -c "$8"`,
		"uname": `echo Linux x86_64`,
		"git":   `echo git version 2`,
		"rsync": `echo rsync version 3`,
		"head":  `exec /usr/bin/head "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	if _, err := run(path, "builders", "add", "rake", "--host", "linux-box"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(path, "doctor"); err != nil || !strings.Contains(out, "Linux x86_64") {
		t.Fatalf("probe: %q, %v", out, err)
	}
	if err := os.Remove(filepath.Join(dir, "rsync")); err != nil {
		t.Fatal(err)
	}
	if out, err := run(path, "builders", "test", "rake"); err == nil || !strings.Contains(out, "rsync missing") {
		t.Fatalf("missing tool: %q, %v", out, err)
	}
}
