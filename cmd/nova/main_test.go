package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ch55secake/nova/internal/agent"
)

// Exercise real symlinks and shell startup, replacing only the final remote
// invocation with an argv recorder. Local tools still use exec.
func TestMain(m *testing.M) {
	if os.Getenv("NOVA_TEST_AGENT") == "1" {
		if filepath.Base(os.Args[0]) == "nova" {
			main()
			return
		}
		args, err := agent.Dispatch(context.Background(), os.Args)
		if err != nil {
			panic(err)
		}
		data, err := json.Marshal(args)
		if err != nil {
			panic(err)
		}
		fmt.Print(string(data))
		os.Exit(42)
	}
	os.Exit(m.Run())
}

func TestAgentShell(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("Zsh not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("NOVA_AGENT_BIN", "")
	t.Setenv("NOVA_TEST_AGENT", "1")
	t.Setenv("OPENCODE_SESSION_ID", "test")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	t.Setenv("__NIX_DARWIN_SET_ENVIRONMENT_DONE", "1")
	if _, err := agent.Integrate("agents", ""); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(home, "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if err := os.Mkdir(filepath.Join(repo, "sub dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "nova.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "cargo"), []byte("#!/bin/sh\nprintf local >&2\nexit 17\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	check := func(script string, want ...string) {
		t.Helper()
		cmd := exec.Command(zsh, "-c", script)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("%s unexpectedly succeeded: %s", script, out)
		}
		code := cmd.ProcessState.ExitCode()
		if len(want) == 0 {
			if code != 17 || string(out) != "local" {
				t.Fatalf("%s: %s (exit %d)", script, out, code)
			}
			return
		}
		var got []string
		if code != 42 || json.Unmarshal(out, &got) != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %s (exit %d), want %q", script, out, code, want)
		}
	}
	check(`env cargo +stable test -- 'two words' '' '$USER'`, "run", "--compact", "--", "cargo", "+stable", "test", "--", "two words", "", "$USER")
	check(`cd 'sub dir' && rustc +stable -o 'my app' main.rs`, "run", "--artifact", "sub dir/my app", "--", "rustc", "+stable", "-o", "my app", "main.rs")
	check("cargo fmt")
	check("cd .. && cargo test")
	check(`sh -c 'cd .. && cargo test'`)
	t.Setenv("OPENCODE_SESSION_ID", "")
	check("cargo test")
	t.Setenv("CODEX_THREAD_ID", "thread")
	check(`sh -c 'cargo check --message-format=json'`, "run", "--", "cargo", "check", "--message-format=json")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conversation")
	check("nix develop -c make check", "run", "--compact", "--", "nix", "develop", "-c", "make", "check")
	check("cd .. && cargo test")
}
