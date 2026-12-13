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
	cmd := &cobra.Command{Use: "bench --edit FILE [flags] -- command [args...]", Short: "Compare cold, warm and single-edit builds", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if b.Count < 1 || b.Edit == "" || strings.TrimSpace(b.Probe) == "" || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(b.TargetEnv) {
			return fmt.Errorf("provide --edit FILE, --toolchain COMMAND, a positive --count and a valid --target-env")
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
		cmd.PrintErrf("#%d %s %s %q · %s\nqueue %s  sync %s  execution %s  total %s\n", r.ID, r.Builder, r.Platform, args, r.Bench.Toolchain, duration(r.Queue), duration(r.Sync), duration(r.Execution), duration(r.Total))
		for i, label := range []string{"cold", "warm", "single-edit"} {
			s := r.Bench.Samples[i]
			slices.Sort(s)
			cmd.PrintErrf("%s  n=%d  median %s  range %s–%s%s\n", label, len(s), duration(median(s)), duration(s[0]), duration(s[len(s)-1]), regression(s, prev[i]))
		}
		return nil
	}}
	cmd.Flags().IntVar(&b.Count, "count", 3, "complete rounds")
	cmd.Flags().StringVar(&b.Edit, "edit", "", "project-relative source file to append a newline to remotely")
	cmd.Flags().StringVar(&b.Probe, "toolchain", "", "builder shell command reporting toolchain versions (required)")
	cmd.Flags().StringVar(&b.TargetEnv, "target-env", "", "environment variable controlling the build output directory (required)")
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
