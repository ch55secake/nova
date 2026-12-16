package cli

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/spf13/cobra"
)

func statsCommand(builder *string) *cobra.Command {
	var filter history.Filter
	var sessions, autoscaling bool
	cmd := &cobra.Command{
		Use:   "stats [flags] [-- command [args...]]",
		Short: "Summarize build outcomes and successful timings by builder",
		RunE: func(cmd *cobra.Command, args []string) error {
			filter.Builder, filter.Argv = *builder, args
			if autoscaling {
				return scaleStats(cmd, filter)
			}
			if sessions {
				observations, err := history.Observations(filter, false)
				if err != nil {
					return err
				}
				return output(cmd).sessionStats(observations)
			}
			runs, err := recentBuilds(filter)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				cmd.Println("No builds found.")
				return nil
			}
			byBuilder := make(map[string][]build.Run)
			for _, r := range runs {
				byBuilder[r.Builder] = append(byBuilder[r.Builder], r)
			}
			d := output(cmd)
			for i, name := range slices.Sorted(maps.Keys(byBuilder)) {
				if i > 0 {
					cmd.Println()
				}
				if err := d.builderStats(name, byBuilder[name]); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false)
	sinceFlag(cmd, &filter)
	cmd.Flags().BoolVar(&sessions, "sessions", false, "group observed builds and local decisions by agent session")
	cmd.Flags().BoolVar(&autoscaling, "autoscaling", false, "show queue pressure and provider usage")
	cmd.MarkFlagsMutuallyExclusive("sessions", "autoscaling")
	cmd.Flags().StringVar(&filter.Project, "project", "", "filter by project directory name")
	cmd.Flags().IntVarP(&filter.Limit, "limit", "n", 100, "maximum number of matching builds across all builders")
	return cmd
}

// History is newest first. Keep that order until the trend windows are split.
func (d display) builderStats(name string, runs []build.Run) error {
	counts := make(map[string]int)
	var total, queue, syncTime, execution, retrieval []time.Duration
	var first *build.Run
	comparable := true
	for i := range runs {
		r := &runs[i]
		counts[r.Status]++
		if r.Status != "succeeded" {
			continue
		}
		if first == nil {
			first = r
		} else if !sameWorkload(first, r) {
			comparable = false
		}
		total = append(total, r.Total)
		queue = append(queue, r.Queue)
		syncTime = append(syncTime, r.Sync)
		execution = append(execution, r.Execution)
		if r.Retrieval > 0 {
			retrieval = append(retrieval, r.Retrieval)
		}
	}
	var outcomes []string
	for _, status := range slices.Sorted(maps.Keys(counts)) {
		outcomes = append(outcomes, fmt.Sprintf("%d %s", counts[status], d.status(status)))
	}
	if _, err := fmt.Fprintf(d.out, "%s  %s\n", d.heading(name), strings.Join(outcomes, ", ")); err != nil || len(total) == 0 {
		return err
	}

	var rows [][]string
	for _, phase := range []struct {
		name  string
		times []time.Duration
	}{
		{"Total", total}, {"Queue", queue}, {"Sync", syncTime},
		{"Execution", execution}, {"Retrieval", retrieval},
	} {
		n := len(phase.times)
		if n == 0 {
			continue
		}
		sorted := slices.Sorted(slices.Values(phase.times))
		// Nearest-rank p95, including the maximum for small samples.
		rows = append(rows, []string{phase.name, strconv.Itoa(n), duration(median(sorted)), duration(sorted[n-1-n/20])})
	}
	if err := d.table([]string{"Phase", "Runs", "Median", "P95"}, rows); err != nil {
		return err
	}
	if half := len(total) / 2; comparable && half >= 3 {
		older, newer := total[len(total)-half:], total[:half]
		slices.Sort(older)
		slices.Sort(newer)
		_, err := fmt.Fprintf(d.out, "Median total: %s earlier, %s recent (%d runs each)\n",
			duration(median(older)), duration(median(newer)), half)
		return err
	}
	return nil
}

func sameWorkload(a, b *build.Run) bool {
	return a.Root == b.Root && a.Dir == b.Dir && a.Platform == b.Platform &&
		slices.Equal(a.Argv, b.Argv) && slices.EqualFunc(a.Artifacts, b.Artifacts,
		func(x, y build.Artifact) bool { return x.Path == y.Path })
}

func median(sorted []time.Duration) time.Duration {
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	lo, hi := sorted[mid-1], sorted[mid]
	return lo + (hi-lo)/2
}
