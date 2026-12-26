package cli

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type rustPolicy struct {
	wrapper, automatic, seed bool
}

func rustFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("sccache", false, "use the builder's sccache for Rust dependencies when available")
	cmd.Flags().Bool("cargo-seed", false, "seed a fresh Cargo target from an idle linked worktree using copy-on-write")
}

func (opts runOptions) rustCache(cmd *cobra.Command, p *workspace.Project, argv []string) rustPolicy {
	ordinary := opts.persistent(p) && !cmd.Flags().Changed("provision") &&
		opts.cacheProbe == "" && !opts.sharedCache
	auto := ordinary && rustBuild(p, argv)
	setting := func(name string, configured *bool) bool {
		if cmd.Flags().Changed(name) {
			value, _ := cmd.Flags().GetBool(name)
			return value
		}
		if configured != nil {
			return *configured
		}
		return auto
	}
	return rustPolicy{
		wrapper:   setting("sccache", p.Cache.Sccache),
		automatic: auto && !cmd.Flags().Changed("sccache") && p.Cache.Sccache == nil,
		seed:      ordinary && setting("cargo-seed", p.Cache.CargoSeed),
	}
}

// Only recognize build invocations with a conventional target layout.
// Never inspect shell snippets or infer a cache from a repository name.
func rustBuild(p *workspace.Project, argv []string) bool {
	if !p.Source.Git || p.Source.Dir != "." {
		return false
	}
	if len(argv) >= 3 && slices.Equal(argv[:3], []string{"nix", "develop", "-c"}) {
		argv = argv[3:]
	}
	if len(argv) < 2 {
		return false
	}
	switch argv[0] {
	case "make":
		if len(argv) != 2 || !slices.Contains([]string{"build", "check", "lint", "test", "cli"}, argv[1]) {
			return false
		}
	case "cargo":
		if strings.HasPrefix(argv[1], "+") {
			argv = argv[1:]
		}
		if len(argv) < 2 || !slices.Contains([]string{"build", "check", "test", "clippy"}, argv[1]) {
			return false
		}
		for _, arg := range argv[2:] {
			if arg == "--" {
				break
			}
			key, _, _ := strings.Cut(arg, "=")
			switch key {
			case "--target-dir", "--target", "--manifest-path", "--config", "--profile", "--release", "-r":
				return false
			}
		}
	default:
		return false
	}
	for _, name := range []string{"Cargo.toml", "Cargo.lock"} {
		if p.Source.ID != "" && !slices.Contains(p.Source.Files, name) {
			return false
		}
		info, err := os.Lstat(filepath.Join(cmp.Or(p.Source.Snapshot, p.Root), name))
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
