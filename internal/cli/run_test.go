package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"
)

func TestCommandArguments(t *testing.T) {
	for _, tc := range []struct {
		prefix []string
		argv   []string
	}{
		{[]string{"-b", "rake"}, []string{"cargo", "test", "--release", "--", "--nocapture"}},
		{[]string{"run", "--builder", "rake", "--"}, []string{"builders", "--help", "", "two words", "a'b"}},
		{[]string{"-b", "rake", "run"}, []string{"go", "test", "--builder", "other", "--version"}},
	} {
		root := New("dev")
		var got []string
		capture := func(cmd *cobra.Command, args []string) error {
			got = args
			if builder, _ := cmd.Flags().GetString("builder"); builder != "rake" {
				t.Errorf("selected builder %q", builder)
			}
			return nil
		}
		root.RunE = capture
		run, _, err := root.Find([]string{"run"})
		if err != nil {
			t.Fatal(err)
		}
		run.RunE = capture
		root.SetArgs(slices.Concat([]string{"--config", filepath.Join(t.TempDir(), "config.toml")}, tc.prefix, tc.argv))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.argv) {
			t.Errorf("got %q, want %q", got, tc.argv)
		}
	}
}

func TestRelativeDirInLinkedWorktree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "apps", "cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := relativeDir(dir); err != nil || got != "apps/cli" {
		t.Fatalf("worktree path: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "nova.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := relativeDir(dir); err != nil || got != "cli" {
		t.Fatalf("project path: %q, %v", got, err)
	}
}
