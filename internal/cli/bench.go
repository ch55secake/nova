package cli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/spf13/cobra"
)

type resolver func() (string, config.Builder, error)

func benchCommand(resolve resolver, c *config.Config) *cobra.Command {
	var b build.Benchmark
	cmd := &cobra.Command{Use: "bench [flags] -- command [args...]", Short: "Compare cold, warm and single-edit builds", Args: commandArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if b.Edit == "" || strings.TrimSpace(b.Probe) == "" || b.TargetEnv == "" {
			return fmt.Errorf("bench requires --edit FILE, --toolchain COMMAND and --target-env NAME; run nova bench --help")
		}
		if b.Count < 1 {
			return fmt.Errorf("--count must be positive")
		}
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(b.TargetEnv) {
			return fmt.Errorf("--target-env must be an environment variable name, e.g. CARGO_TARGET_DIR")
		}
		name, primary, err := resolve()
		if err != nil {
			return err
		}
		r := &build.Run{Bench: &b}
		opts := runOptions{result: r, noArtifacts: true}
		if err := opts.runCommand(cmd, name, primary, c.Builders[primary.Fallback], args); err != nil {
			return err
		}
		if r.Bench == nil || r.ID == 0 {
			return fmt.Errorf("missing benchmark result or history ID")
		}
		for _, samples := range r.Bench.Samples {
			if len(samples) != b.Count {
				return fmt.Errorf("incomplete benchmark results")
			}
		}
		store, err := history.Open()
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		prev, err := store.RecordBenchmark(r)
		if err != nil {
			return err
		}
		d := displayFor(cmd.ErrOrStderr())
		d.message("benchmark #%d on %s (%s)", r.ID, r.Builder, r.Platform)
		d.field("Command", commandLine(args))
		d.field("Toolchain", strings.TrimSpace(r.Bench.Toolchain))
		d.field("Total", fmt.Sprintf("%s (queue %s, sync %s, run %s)", duration(r.Total), duration(r.Queue), duration(r.Sync), duration(r.Execution)))
		for i, label := range []string{"cold", "warm", "single-edit"} {
			s := r.Bench.Samples[i]
			slices.Sort(s)
			d.field(label, fmt.Sprintf("median %s, range %s–%s (n=%d)%s", duration(median(s)), duration(s[0]), duration(s[len(s)-1]), len(s), regression(s, prev[i])))
		}
		return nil
	}}
	cmd.Example = "  nova bench --edit src/main.rs --toolchain 'rustc -V' --target-env CARGO_TARGET_DIR -- cargo build"
	cmd.Flags().IntVar(&b.Count, "count", 3, "run `N` complete rounds")
	cmd.Flags().StringVar(&b.Edit, "edit", "", "append a newline to project-relative `FILE` remotely (required)")
	cmd.Flags().StringVar(&b.Probe, "toolchain", "", "shell `COMMAND` reporting toolchain versions (required)")
	cmd.Flags().StringVar(&b.TargetEnv, "target-env", "", "output directory environment variable `NAME` (required)")
	return cmd
}

func regression(current, previous []time.Duration) string {
	if len(current) < 3 || len(previous) < 3 {
		return ""
	}
	slices.Sort(previous)
	old := median(previous)
	if old <= 0 {
		return ""
	}
	delta := 100 * (float64(median(current))/float64(old) - 1)
	if delta >= 10 {
		return fmt.Sprintf("  regression +%.1f%%", delta)
	}
	return fmt.Sprintf("  %+.1f%%", delta)
}
