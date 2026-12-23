package cli

import (
	"github.com/ch55secake/nova/internal/agent"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func integrateCommand() *cobra.Command {
	group := &cobra.Command{Use: "integrate", Short: "Manage automatic agent command routing"}
	var dir string
	group.PersistentFlags().StringVar(&dir, "dir", "", "use a dedicated output directory without editing .zshenv")
	for _, action := range []struct{ name, help string }{
		{"agents", "Install Zsh integration for OpenCode, Codex and Antigravity"},
		{"status", "Inspect the installed agent integration"},
		{"remove", "Uninstall the agent integration"},
	} {
		group.AddCommand(&cobra.Command{
			Use: action.name, Short: action.help, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				message, err := agent.Integrate(cmd.Name(), dir)
				if err == nil {
					cmd.Println(message)
				}
				return err
			},
		})
	}
	return group
}

func routingCommand() *cobra.Command {
	group := &cobra.Command{Use: "routing", Short: "Manage automatic routing across Git worktrees"}
	for _, action := range []struct{ name, help string }{
		{"enable", "Opt in all worktrees of this repository"},
		{"disable", "Revoke repository opt-in (root nova.toml still applies)"},
		{"status", "Show whether this worktree opts in and why"},
	} {
		var worktree, quiet bool
		cmd := &cobra.Command{
			Use: action.name, Short: action.help, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				r, err := workspace.DiscoverRouting(cmd.Context(), ".")
				if err != nil {
					return err
				}
				if action.name != "status" {
					if err := r.Set(action.name == "enable", worktree); err != nil {
						return err
					}
					if !worktree {
						cmd.Printf("Repository opt-in: %sd\n", action.name)
					}
				}
				enabled, source, err := r.Status()
				if err != nil {
					return err
				}
				if quiet {
					if !enabled {
						return ExitCode(1)
					}
					return nil
				}
				state := "disabled"
				if enabled {
					state = "enabled"
				}
				cmd.Printf("%s (%s): %s\n", state, source, r.Root)
				return nil
			},
		}
		switch action.name {
		case "status":
			cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Exit silently with success only when enabled")
		case "disable":
			cmd.Flags().BoolVar(&worktree, "worktree", false, "Disable only this worktree, even with nova.toml")
		case "enable":
			cmd.Flags().BoolVar(&worktree, "worktree", false, "Remove this worktree's opt-out and resume inheritance")
		}
		group.AddCommand(cmd)
	}
	return group
}
