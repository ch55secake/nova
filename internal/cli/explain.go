package cli

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/agent"
	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func explainCommand(resolve resolver, c *config.Config, opts *runOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "explain [flags] -- command [args...]",
		Short:   "Explain agent routing or an explicit run without contacting builders",
		Args:    commandArgs,
		Example: "  nova explain -- cargo test\n  nova explain --run -- make build",
		RunE: func(cmd *cobra.Command, args []string) error {
			return explain(cmd, args, resolve, *c, *opts)
		},
	}
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().Bool("run", false, "explain explicit nova run instead of automatic agent routing")
	return cmd
}

func explain(cmd *cobra.Command, args []string, resolve resolver, c config.Config, opts runOptions) error {
	d := output(cmd)
	// Run flags represent an explicit invocation, bypassing the agent's
	// classifier, output defaults and rustc artifact inference.
	explicit, _ := cmd.Flags().GetBool("run")
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if f.Name != "config" && f.Name != "run" && f.Name != "help" {
			explicit = true
		}
	})
	input := args
	if explicit {
		input = nil
	}
	plan, err := agent.Plan(cmd.Context(), input)
	if err != nil {
		return err
	}
	d.field("Worktree", d.localPath(plan.Root))
	d.field("Opt-in", plan.Source)
	switch {
	case explicit:
		d.field("Route", "remote (explicit nova run)")
	case !plan.Remote:
		reason := plan.Rule
		if plan.Skipped {
			reason = plan.Source
		}
		d.field("Route", "local ("+reason+")")
		d.field("Output", "local tool defaults")
		d.field("Artifacts", "no retrieval")
		return nil
	default:
		d.field("Route", "remote (agent: "+plan.Rule+")")
		opts.compact = plan.Compact
		if plan.Artifact != "" {
			opts.artifacts = []string{plan.Artifact}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	project, err := workspace.Inspect(cwd)
	if err != nil {
		return err
	}
	if project.Root != plan.Root {
		d.field("Project", d.localPath(project.Root))
	}
	outputs, req, err := opts.workload(project, args)
	if err != nil {
		return err
	}
	mode := "full streams"
	if opts.compact {
		mode = "compact"
	}
	d.field("Output", mode)
	d.field("Artifacts", cmp.Or(commandLine(outputs), "none"))
	if opts.cacheProbe != "" {
		d.field("Artifact cache", "enabled (probe not run)")
	}
	if opts.sharedCache {
		state := "bypass (no matching user policy)"
		if c.Policy.Shared.Allows(project.Root, project.Source.Dir, args, outputs) {
			state = "requires trusted host and complete worker identity"
		}
		d.field("Shared cache", state)
	}
	rust := opts.rustCache(cmd, project, args)
	if rust.wrapper {
		d.field("Rust cache", "sccache requested")
	}
	if rust.seed {
		d.field("Cargo seed", "copy-on-write requested for a new target on a compatible builder")
	}
	d.section("Builder requirements")
	d.field("Platform", cmp.Or(req.Platform, "any supported"))
	d.field("Required tools", cmp.Or(strings.Join(req.Tools, ", "), "none configured"))
	if len(c.Policy.Excluded) > 0 {
		d.field("Policy excludes", commandLine(c.Policy.Excluded))
	}
	d.section("Builder selection")
	if cmd.Flags().Changed("provision") {
		name, _ := cmd.Flags().GetString("provision")
		p, ok := c.Policy.Providers[name]
		if !ok {
			return fmt.Errorf("unknown provider %q; configure it in policy.toml", name)
		}
		d.field("Provider", name)
		if p.IdleTimeout != "" {
			d.field("Idle timeout", p.IdleTimeout)
		}
		d.field("Fallback", "none (provider only)")
	} else {
		name, b, err := resolve()
		if err != nil {
			return err
		}
		mode := "default"
		if cmd.Flags().Changed("builder") {
			mode = "pinned"
		} else if cmd.Flags().Changed("prefer") {
			mode = "preferred"
		}
		d.field("Primary", candidate(name, req.Platform)+" ("+mode+")")
		if host, err := os.Hostname(); err == nil && host != "" {
			d.field("Queue", "rotate between submitting hosts (this host: "+displayArg(host)+"), oldest eligible request per host")
		}
		if a := c.Policy.Autoscaling; a.Enabled {
			reason := overflowReason(a, project, req, outputs)
			if mode == "pinned" {
				reason = "disabled by builder pin"
			}
			if reason == "" {
				reason = fmt.Sprintf("%s (%s), %d queued for %s or wait %s, %d starts/day", a.Provider, a.Platform, a.MinQueued, a.Pressure, a.MaxWait, a.Daily)
				if a.MinQueued > 1 {
					reason += " (includes shared queue pressure)"
				}
				if cmd.Flags().Changed("predictive") {
					a.Predictive, _ = cmd.Flags().GetBool("predictive")
				}
				if a.Predictive {
					reason += " (predictive with sufficient history)"
				}
				if a.Observe {
					reason += " (observe only)"
				}
			}
			d.field("Autoscaling", reason)
		}
		fallback := fallbackName(b, outputs)
		switch {
		case fallback != "":
			d.field("Fallback", candidate(fallback, req.Platform)+" if busy, unavailable or incompatible")
			r := &build.Run{Root: project.Root, Dir: project.Source.Dir, Argv: args}
			a := history.Forecast(cmd.Context(), r, history.Candidate{Name: name, Platform: req.Platform}, history.Candidate{Name: fallback, Platform: req.Platform}, time.Now())
			d.field("Affinity", affinityText(a)+" (offline estimate; requires live confirmation)")
		case mode == "pinned":
			d.field("Fallback", "disabled by builder pin")
		case len(outputs) > 0:
			d.field("Fallback", "disabled by artifact retrieval")
		default:
			d.field("Fallback", "none configured")
		}
		others := slices.DeleteFunc(slices.Sorted(maps.Keys(c.Builders)), func(n string) bool { return n == name || n == fallback })
		if len(others) > 0 {
			d.field("Not candidates", strings.Join(others, ", "))
		}
	}
	d.field("Live checks", "platform, tools, reachability and free slots are unverified")
	return nil
}

func candidate(name, platform string) string {
	last := history.LastPlatform(name)
	if last == "" {
		return name + " (platform unknown)"
	}
	note := "last seen " + displayArg(last)
	if platform != "" && platform != last {
		note += ", incompatible if unchanged"
	}
	return name + " (" + note + ")"
}
