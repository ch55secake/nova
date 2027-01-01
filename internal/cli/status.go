package cli

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os/exec"
	"slices"
	"strings"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func statusCommand(c *config.Config, selected *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show routing, registered builders and active builds",
		Long:  "Show this worktree's routing and a snapshot of builds started on this machine.\nUse nova doctor to check connectivity or nova sessions --live to follow builds.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			names := slices.Sorted(maps.Keys(c.Builders))
			if *selected != "" {
				if _, ok := c.Builders[*selected]; !ok {
					return fmt.Errorf("unknown builder %q; run nova builders list", *selected)
				}
				names = []string{*selected}
			}
			d := output(cmd)
			r, err := workspace.DiscoverRouting(cmd.Context(), ".")
			if err != nil {
				if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 128 {
					return fmt.Errorf("inspect worktree routing: %w", err)
				}
				d.field("Routing", "unavailable (no Git worktree detected)")
			} else {
				enabled, source, err := r.Status()
				if err != nil {
					return fmt.Errorf("read routing for %s: %w", r.Root, err)
				}
				d.field("Worktree", d.localPath(r.Root))
				d.field("Routing", d.routing(enabled, source))
			}
			for i, name := range names {
				if name == c.Default {
					names[i] += " (default)"
				}
			}
			if len(names) == 0 {
				d.field("Builders", "none; run nova builders add NAME")
			} else {
				d.field("Builders", strings.Join(names, ", "))
				if c.Default == "" && *selected == "" {
					d.field("Default builder", "none; run nova builders default NAME")
				}
			}

			active, err := history.Observations(history.Filter{Builder: *selected, Limit: math.MaxInt}, true)
			if err != nil {
				return fmt.Errorf("read active builds: %w", err)
			}
			if len(active) == 0 {
				return d.writeField("Active builds", "none")
			}
			d.field("Active builds", len(active))
			cmd.Println()
			return d.sessions(active, true)
		},
	}
}
