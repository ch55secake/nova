package cli

import (
	"path/filepath"
	"slices"
	"strings"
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
		{[]string{"-b", "rake", "run"}, []string{"go", "test", "--builder", "other", "--version", "--json"}},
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

func TestConflictingBuilderFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, args := range [][]string{
		{"--prefer", "rake", "-b", "aegis", "make"},
		{"-b", "aegis", "run", "--prefer", "rake", "--", "make"},
	} {
		if _, err := run(path, args...); err == nil || !strings.Contains(err.Error(), "prefer") || !strings.Contains(err.Error(), "builder") {
			t.Fatalf("%v: expected conflicting flags, got %v", args, err)
		}
	}
}

func TestArtifactFlags(t *testing.T) {
	cmd := New("dev")
	cmd.SetArgs([]string{"--config", filepath.Join(t.TempDir(), "config.toml"), "run",
		"--artifact", "one,two", "--artifact", "three", "--", "make", "--artifact", "four"})
	run, _, err := cmd.Find([]string{"run"})
	if err != nil {
		t.Fatal(err)
	}
	run.RunE = func(cmd *cobra.Command, args []string) error {
		paths, err := cmd.Flags().GetStringArray("artifact")
		if err != nil || !slices.Equal(paths, []string{"one,two", "three"}) || !slices.Equal(args, []string{"make", "--artifact", "four"}) {
			t.Fatalf("paths %q, command %q, error %v", paths, args, err)
		}
		return nil
	}
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}
