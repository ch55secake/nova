package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
)

func TestExplainOffline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("CARGO_CRATE_NAME", "")
	t.Setenv("CARGO_PKG_NAME", "")
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(cfg, "nova")
	repo := filepath.Join(home, "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sub := filepath.Join(repo, "sub")
	for _, dir := range []string{cfg, sub} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(sub)
	canonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(cfg, "config.toml")
	write(path, `default_builder = "first"
[builders.first]
host = "one"
fallback = "second"
[builders.second]
host = "two"
fallback = "first"
[builders.third]
host = "three"`)
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	t.Setenv("MARKER", filepath.Join(home, "called"))
	for _, name := range []string{"ssh", "rsync", "make", "provider"} {
		write(filepath.Join(home, name), "#!/bin/sh\necho called >> \"$MARKER\"\nexit 11\n")
	}
	write(filepath.Join(cfg, "policy.toml"), fmt.Sprintf(`excluded_hosts=["blocked"]
[autoscaling]
enabled=true
provider="sandbox"
platform="linux/amd64"
[providers.sandbox]
idle_timeout="2h"
check=["/bin/false"]
renew=["/bin/false"]
create=[%q, "private-token"]
destroy=[%q]
[shared_cache]
project=%q
dir="sub"
command=["make","build"]
output="bin/app"
path="/private-token"
identity="/private-token/helper"
namespace="test"
trusted_hosts=["one"]
max_entry_mib=10
max_mib=50`, filepath.Join(home, "provider"), filepath.Join(home, "provider"), canonical))
	check := func(args []string, want ...string) {
		t.Helper()
		got, err := run(path, append([]string{"explain"}, args...)...)
		if err != nil || strings.Contains(got, "private-token") {
			t.Fatalf("%s: %v", got, err)
		}
		for _, part := range want {
			if !strings.Contains(got, part) {
				t.Fatalf("missing %q in %s", part, got)
			}
		}
	}
	check([]string{"--", "make", "build"}, "local (no opt-in)")
	check([]string{"--run", "--", "make", "build"}, "remote (explicit nova run)", "Primary: first", "platform unknown", "Fallback: second")
	check([]string{"--cargo-seed", "--", "cargo", "test"}, "Cargo seed: copy-on-write requested")
	write(filepath.Join(repo, "nova.toml"), "[cache]\ncargo_seed = true\n")
	check([]string{"--", "nix", "develop", "-c", "cargo", "build"}, "Cargo seed: copy-on-write requested")
	if got, err := run(path, "explain", "--cargo-seed=false", "--", "cargo", "test"); err != nil || strings.Contains(got, "Cargo seed:") {
		t.Fatalf("seed override: %s: %v", got, err)
	}
	write(filepath.Join(repo, "nova.toml"), `[requirements]
platform="linux/amd64"
tools=["git"]
[[artifacts]]
command=["make","build"]
paths=["bin/app"]`)
	check([]string{"--run", "--shared-cache", "--", "make", "build"}, "Shared cache: requires trusted host")
	check([]string{"--run", "--shared-cache", "--artifact", "bin/app", "--", "make", "other"}, "Shared cache: bypass")
	check([]string{"--", "nix", "develop", "-c", "cargo", "test", "--", "private-token"}, "Opt-in: nova.toml", "cargo test rule", "Output: compact", "Policy excludes: blocked", "Not candidates: third")
	check([]string{"--", "nix", "develop", "-c", "make", "check"}, "make check rule", "Output: compact")
	check([]string{"--", "go", "test"}, "Autoscaling: sandbox (linux/amd64), 2 queued for 15s or wait 45s, 5 starts/day", "shared queue pressure", "rotate between submitting hosts")
	check([]string{"--predictive", "--", "go", "test"}, "predictive with sufficient history")
	check([]string{"--", "cargo", "fmt"}, "local (cargo fmt edits files")
	check([]string{"--", "cargo", "test", "--message-format=json"}, "Output: full streams")
	check([]string{"--", "ruff", "check", "--fix=private-token"}, "local (ruff local-only option --fix)")
	check([]string{"--", "./private-token"}, "local (no agent shim")
	check([]string{"--", "make", "build"}, "Artifacts: bin/app", "disabled by artifact retrieval")
	check([]string{"--", "rustc", "main.rs", "-o", "demo"}, "Artifacts: sub/demo", "disabled by artifact retrieval")
	check([]string{"--prefer", "second", "--no-artifacts", "--requires", "go", "--", "make", "build"}, "Artifacts: none", "Primary: second", "preferred", "Fallback: first", "Required tools: git, go")
	check([]string{"-b", "first", "--", "go", "test"}, "pinned", "Autoscaling: disabled by builder pin")
	check([]string{"--provision", "sandbox", "--artifact", "result", "--artifact-cache", "private-token", "--", "make", "build"}, "Provider: sandbox", "Artifacts: result", "none (provider only)")
	if _, err := run(path, "explain", "--platform", "darwin/arm64", "--", "make", "test"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting requirement: %v", err)
	}
	for _, p := range []string{os.Getenv("MARKER"), filepath.Join(home, ".nova")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("explain had side effects: %s: %v", p, err)
		}
	}
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Save(&build.Run{Builder: "first", Platform: "darwin/arm64", Status: "succeeded", Started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check([]string{"--", "go", "test"}, "last seen darwin/arm64, incompatible if unchanged", "Fallback: second", "unverified")
	write(filepath.Join(repo, "nova.toml"), "[autoscaling]\nenabled=false\n")
	check([]string{"--", "go", "test"}, "Autoscaling: disabled by project")
	write(filepath.Join(repo, "nova.toml"), "[requirements]\nplatform='darwin/arm64'\n")
	check([]string{"--", "go", "test"}, "Autoscaling: incompatible provider platform")
	if runs, err := store.List(history.Filter{Limit: 10}); err != nil || len(runs) != 1 {
		t.Fatalf("unexpected history: %v %v", runs, err)
	}
}
