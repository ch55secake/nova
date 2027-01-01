package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testHome(t testing.TB) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(configDir, "nova")
}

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
	dir, _ := testHome(t)
	path := filepath.Join(dir, "nova", "config.toml")
	check := func(want string, args ...string) {
		t.Helper()
		got, err := run(path, args...)
		if err != nil || !strings.Contains(got, want) {
			t.Fatalf("%v: got %q, %v; want %q", args, got, err, want)
		}
	}
	check("Registered", "builders", "add", "linux-builder", "--host", "linux-box", "--max-jobs", "1")
	check("Registered", "builders", "add", "mac-builder", "--fallback", "linux-builder")
	check("* linux-builder\tlinux-box\n  mac-builder\tmac-builder", "builders", "list")
	check("Max jobs: auto", "builders", "show", "mac-builder")
	check("Max jobs: 1", "builders", "show", "linux-builder")
	check("", "builders", "set", "linux-builder", "--max-jobs", "4")
	check("Host: linux-box\nMax jobs: 4\nDefault: true", "builders", "show", "linux-builder")
	check("", "builders", "set", "linux-builder", "--fallback", "mac-builder")
	check("Max jobs: 4\nDefault: true\nFallback: mac-builder", "builders", "show", "linux-builder")
	check("Default: false\nFallback: linux-builder", "builders", "show", "mac-builder")
	check("", "builders", "set", "linux-builder", "--max-jobs", "auto")
	check("Host: linux-box\nMax jobs: auto\nDefault: true\nFallback: mac-builder", "builders", "show", "linux-builder")
	if _, err := run(path, "builders", "remove", "mac-builder"); err == nil {
		t.Fatal("removed a builder in use as a fallback")
	}
	check("", "builders", "set", "linux-builder", "--fallback=")
	check("", "builders", "default", "mac-builder")
	check("* mac-builder", "builders", "list")
	check("", "builders", "remove", "mac-builder")
	if _, err := run(path, "doctor"); err == nil || !strings.Contains(err.Error(), "no default") {
		t.Fatalf("expected no automatic fallback, got %v", err)
	}
}

func TestRejectInvalidChanges(t *testing.T) {
	dir, _ := testHome(t)
	path := filepath.Join(dir, "config.toml")
	if _, err := run(path, "builders", "add", "mac-builder"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "mac-builder", "--host", "other"},
		{"add", "other", "--host=-oProxyCommand=bad"},
		{"add", "other", "--max-jobs", "0"},
		{"set", "unknown", "--max-jobs", "2"},
		{"set", "mac-builder"},
		{"set", "mac-builder", "--max-jobs", "0"},
		{"set", "mac-builder", "--max-jobs", "-1"},
		{"set", "mac-builder", "--max-jobs", "lots"},
		{"set", "mac-builder", "--fallback", "unknown"},
		{"set", "mac-builder", "--fallback", "mac-builder"},
		{"add", "mirror", "--host", "mac-builder", "--fallback", "mac-builder"},
		{"default", "unknown"},
	} {
		if _, err := run(path, append([]string{"builders"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if got, err := run(path, "builders", "list"); err != nil || got != "* mac-builder\tmac-builder\n" {
		t.Fatalf("unexpected config: %q, %v", got, err)
	}
}

func TestUserPolicy(t *testing.T) {
	dir, cfg := testHome(t)
	path := filepath.Join(dir, "custom.toml")
	if _, err := run(path, "builders", "add", "demo", "--host", "private.local"); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(cfg, "policy.toml")
	if err := os.MkdirAll(filepath.Dir(policy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, []byte(`excluded_hosts=["PRIVATE"]`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, filepath.Join(dir, "new.toml")} {
		if _, err := run(p, "builders", "add", "private"); err == nil || !strings.Contains(err.Error(), "excluded") {
			t.Fatalf("policy ignored: %v", err)
		}
	}
}

func TestDoctor(t *testing.T) {
	dir, cfg := testHome(t)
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
	if err := os.MkdirAll(cfg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "policy.toml"), []byte("[routes]\noffline = ['linux-box']"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := run(path, "builders", "add", "linux-builder", "--host", "offline"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(path, "builders", "add", "linux-box", "--fallback", "linux-builder"); err == nil {
		t.Fatal("accepted overlapping fallback route")
	}
	if out, err := run(path, "doctor"); err != nil || !strings.Contains(out, "Builder: linux-box (reachable)") ||
		!strings.Contains(out, "Platform: Linux x86_64") || !strings.Contains(out, "cargo: not found (optional)") {
		t.Fatalf("probe: %q, %v", out, err)
	}
	if err := os.Remove(filepath.Join(dir, "rsync")); err != nil {
		t.Fatal(err)
	}
	if out, err := run(path, "builders", "test", "linux-builder"); err == nil || !strings.Contains(out, "rsync missing") {
		t.Fatalf("missing tool: %q, %v", out, err)
	}
}

func TestUsageHints(t *testing.T) {
	dir, _ := testHome(t)
	for _, tc := range []struct {
		args []string
		hint string
	}{
		{[]string{"providers", "statuz"}, "nova providers status --help"},
		{[]string{"builders", "unknown"}, "nova builders --help"},
		{[]string{"builders", "show"}, "nova builders show NAME"},
		{[]string{"history", "show"}, "nova history show ID"},
		{[]string{"sessions", "--missing"}, "nova sessions --help"},
	} {
		out, err := run(filepath.Join(dir, "config.toml"), tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.hint) || out != "" {
			t.Errorf("%v: got %q, %v; want an error pointing to %s", tc.args, out, err, tc.hint)
		}
	}
}
