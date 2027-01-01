package cli

import (
	"os"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/discovery"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func affectedCommand(resolve resolver, c *config.Config) *cobra.Command {
	var base string
	var plan, full, compact, timings bool
	cmd := &cobra.Command{Use: "affected [flags] -- test-command [args...]", Short: "Run tests affected by working-tree changes", Args: commandArgs, RunE: func(cmd *cobra.Command, args []string) error {
		diag := displayFor(cmd.ErrOrStderr())
		started := time.Now()
		var selection time.Duration
		if timings {
			defer func() {
				diag.message("test selection %s, total %s", duration(selection), duration(time.Since(started)))
			}()
		}
		fallback := func(reason string) error {
			if !full {
				selection = time.Since(started)
			}
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			if plan {
				return output(cmd).line("full suite (" + reason + "): " + commandLine(args))
			}
			if !full {
				diag.message("%s; running full suite", reason)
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
		child := &cobra.Command{}
		child.SetContext(cmd.Context())
		child.SetOut(&out)
		child.SetErr(cmd.ErrOrStderr())
		// Isolate discovery writes from the test command. Keep Git objects
		// in the builder's usual snapshot cache between previews.
		disposable := privateProject(p)
		disposable.Source.Graph = graphSnapshot(p.Source)
		discover := runOptions{snapshot: disposable, result: &probe, noArtifacts: true, tools: []string{args[0]}}
		if err := discover.runCommand(child, name, b, c.Builders[b.Fallback], a.Probe); err != nil {
			return fallback("test discovery failed: " + err.Error())
		}
		if out.overflow {
			return fallback("test inventory too large")
		}
		selected := a.Select(out.data.Bytes(), probe.RemoteRoot)
		if len(selected) == 0 {
			return fallback("incomplete inventory, unknown inputs or all tests affected")
		}
		selection = time.Since(started)
		if plan {
			return output(cmd).line("affected (" + count(int64(len(changed)), "changed file") + "): " + commandLine(selected))
		}
		// Build tags and toolchain affect the selection. Use the builder
		// that supplied the inventory, even if it was the fallback.
		b = c.Builders[probe.Builder]
		b.Fallback = ""
		diag.message("affected tests: %s", commandLine(selected))
		opts := runOptions{compact: compact, snapshot: p, noArtifacts: true, platform: probe.Platform}
		return opts.runCommand(cmd, probe.Builder, b, config.Builder{}, selected)
	}}
	cmd.Example = "  nova affected --plan -- go test ./..."
	cmd.Flags().StringVar(&base, "base", "HEAD", "compare the frozen working tree with Git revision `REV`")
	cmd.Flags().BoolVar(&plan, "plan", false, "preview the selection without running tests")
	cmd.Flags().BoolVar(&full, "full", false, "run the original suite without selection")
	cmd.Flags().BoolVar(&compact, "compact", false, "summarize output and save full streams in history")
	cmd.Flags().BoolVar(&timings, "timings", false, "report selection and end-to-end wall time")
	rustFlags(cmd)
	cmd.Flags().SetInterspersed(false)
	return cmd
}
