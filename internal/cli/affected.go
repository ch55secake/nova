package cli

import (
	"os"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/discovery"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func affectedCommand(resolve resolver, c *config.Config) *cobra.Command {
	var base string
	var plan, full, compact bool
	cmd := &cobra.Command{Use: "affected [flags] -- test-command [args...]", Short: "Run tests affected by working-tree changes", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		fallback := func(reason string) error {
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			if plan {
				cmd.Printf("full suite (%s): %s\n", reason, commandLine(args))
				return nil
			}
			if !full {
				cmd.PrintErrf("nova: %s; running full suite\n", reason)
			}
			selected, _ := cmd.Flags().GetString("builder")
			return (runOptions{compact: compact}).dispatch(cmd, args, resolve, c, selected, "")
		}
		if full {
			return fallback("requested")
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		p, err := workspace.Scan(cmd.Context(), cwd)
		if err != nil {
			return err
		}
		outputs, err := p.Outputs(args, nil, false)
		if err != nil {
			return err
		}
		if len(outputs) > 0 {
			return fallback("command publishes artifacts")
		}
		stage, err := os.MkdirTemp("", "nova-affected-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(stage) }()
		if err := freezeGraph(cmd.Context(), p, stage); err != nil {
			return fallback("cannot freeze test sources: " + err.Error())
		}
		changed, err := p.Changes(cmd.Context(), base)
		if err != nil {
			return fallback(err.Error())
		}
		if len(changed) == 0 {
			return fallback("no changed inputs")
		}
		a := discovery.Affected(args, changed)
		if a == nil {
			return fallback("unsupported selection or shared inputs changed")
		}
		name, b, err := resolve()
		if err != nil {
			return err
		}
		var probe build.Run
		var out inventory
		if len(a.Probe) > 0 {
			child := &cobra.Command{}
			child.SetContext(cmd.Context())
			child.SetOut(&out)
			child.SetErr(cmd.ErrOrStderr())
			// Isolate discovery writes from the test command. Keep Git objects
			// in the builder's usual snapshot cache between previews.
			disposable := privateProject(p)
			disposable.Source.Graph = graphSnapshot(p.Source)
			opts := runOptions{snapshot: disposable, result: &probe, noArtifacts: true, tools: []string{args[0]}}
			if err := opts.runCommand(child, name, b, c.Builders[b.Fallback], a.Probe); err != nil {
				return fallback("test discovery failed: " + err.Error())
			}
			if out.overflow {
				return fallback("test inventory too large")
			}
			// The selected packages depend on the build tags and toolchain
			// of the builder that supplied the inventory.
			name, b = probe.Builder, c.Builders[probe.Builder]
			b.Fallback = ""
		}
		selected := a.Select(out.data.Bytes(), probe.RemoteRoot)
		if len(selected) == 0 {
			return fallback("incomplete inventory, unknown inputs or all tests affected")
		}
		if plan {
			cmd.Printf("affected (%d changed files): %s\n", len(changed), commandLine(selected))
			return nil
		}
		cmd.PrintErrf("nova: affected tests: %s\n", commandLine(selected))
		opts := runOptions{compact: compact, snapshot: p, noArtifacts: true, platform: probe.Platform}
		return opts.runCommand(cmd, name, b, c.Builders[b.Fallback], selected)
	}}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Git commit to compare with the frozen working tree")
	cmd.Flags().BoolVar(&plan, "plan", false, "preview the selection without running tests")
	cmd.Flags().BoolVar(&full, "full", false, "run the original suite without selection")
	cmd.Flags().BoolVar(&compact, "compact", false, "summarize output and save full streams in history")
	cmd.Flags().SetInterspersed(false)
	return cmd
}
