package cli

import (
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
)

func sinceFlag(cmd *cobra.Command, f *history.Filter) {
	value := cmd.Flags().String("since", "", "include starts since `TIME` (24h, YYYY-MM-DD or RFC3339)")
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if !cmd.Flags().Changed("since") {
			return nil
		}
		if t, err := time.ParseInLocation(time.DateOnly, *value, time.Local); err == nil {
			f.Since = t
		} else if t, err := time.Parse(time.RFC3339Nano, *value); err == nil {
			f.Since = t
		} else if d, err := time.ParseDuration(*value); err == nil && d > 0 {
			f.Since = time.Now().Add(-d)
		} else {
			return fmt.Errorf("invalid --since: use a positive duration like 24h, YYYY-MM-DD or an RFC3339 timestamp")
		}
		if !time.Unix(0, f.Since.UnixNano()).Equal(f.Since) {
			return fmt.Errorf("--since is outside the supported history range")
		}
		return nil
	}
}

func recentBuilds(filter history.Filter) ([]build.Run, error) {
	if filter.Limit < 1 {
		return nil, fmt.Errorf("--limit must be positive")
	}
	store, err := history.Open()
	if err != nil {
		return nil, fmt.Errorf("open build history: %w", err)
	}
	defer func() { _ = store.Close() }()
	runs, err := store.List(filter)
	if err != nil {
		return nil, fmt.Errorf("list builds: %w", err)
	}
	return runs, nil
}

func historyCommand(builder *string) *cobra.Command {
	var filter history.Filter
	list := &cobra.Command{
		Use: "history", Short: "List builds recorded on this machine", Args: subcommandArgs,
		Example: "  nova history --since 24h\n  nova history show 42\n  nova history logs 42",
		RunE: func(cmd *cobra.Command, _ []string) error {
			filter.Builder = *builder
			runs, err := recentBuilds(filter)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				cmd.Println("No builds found.")
				return nil
			}
			if d := output(cmd); d.width > 0 {
				return d.history(runs)
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(w, "ID\tSTARTED\tPROJECT\tBUILDER\tSTATUS\tTOTAL\tCOMMAND"); err != nil {
				return err
			}
			for _, r := range runs {
				if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Started.Format("01-02 15:04:05"),
					displayArg(r.Project), r.Builder, r.Status, duration(r.Total), commandLine(r.Argv)); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
	sinceFlag(list, &filter)
	list.AddCommand(exportHistoryCommand())
	list.Flags().StringVar(&filter.Project, "project", "", "filter by project directory `NAME`")
	list.Flags().IntVarP(&filter.Limit, "limit", "n", 20, "show at most `N` builds")
	list.AddCommand(&cobra.Command{
		Use: "logs ID", Short: "Replay full stdout and stderr from a compact build", Args: oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id < 1 {
				return fmt.Errorf("invalid build ID %q; run nova history", args[0])
			}
			return history.Replay(id, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	})
	list.AddCommand(&cobra.Command{
		Use: "show ID", Short: "Show a build's timings, transfers and result", Args: oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id < 1 {
				return fmt.Errorf("invalid build ID %q; run nova history", args[0])
			}
			store, err := history.Open()
			if err != nil {
				return fmt.Errorf("open build history: %w", err)
			}
			defer func() { _ = store.Close() }()
			r, err := store.Get(id)
			if err != nil {
				return fmt.Errorf("%w; run nova history to list builds", err)
			}
			showBuild(cmd, r)
			return nil
		},
	})
	return list
}

func (d display) history(runs []build.Run) error {
	header := []string{"ID", "Status"}
	if d.width >= 50 {
		header = append(header, "Builder", "Total")
	}
	if d.width >= 75 {
		header = append(header, "Project")
	}
	if d.width >= 98 {
		header = append(header, "Started")
	}
	rows := make([][]string, 0, len(runs))
	for _, r := range runs {
		row := []string{strconv.FormatInt(r.ID, 10), d.status(r.Status)}
		if d.width >= 50 {
			row = append(row, ansi.Truncate(r.Builder, 10, "…"), duration(r.Total))
		}
		if d.width >= 75 {
			row = append(row, ansi.Truncate(displayArg(r.Project), 18, "…"))
		}
		if d.width >= 98 {
			row = append(row, r.Started.Format("01-02 15:04"))
		}
		rows = append(rows, append(row, commandLine(r.Argv)))
	}
	// Only the command is a preview. Keep build IDs and results intact.
	space := d.width
	for i, title := range header {
		space -= columnWidth(title, rows, i) + 2
	}
	if space >= len("Command") {
		for _, row := range rows {
			row[len(header)] = ansi.Truncate(row[len(header)], space, "…")
		}
	}
	return d.table(append(header, "Command"), rows)
}

func showBuild(cmd *cobra.Command, r build.Run) {
	d := output(cmd)
	d.field("Build", d.heading(strconv.FormatInt(r.ID, 10)))
	d.field("Status", d.status(r.Status))
	if r.FailedPhase != "" {
		d.field("Failure phase", r.FailedPhase)
	}
	if r.ExitCode != nil {
		d.field("Command exit", *r.ExitCode)
	}
	d.field("Command", commandLine(r.Argv))
	d.field("Started", r.Started.Format(time.RFC3339))
	if r.Session != "" {
		d.field("Session", r.Session)
	}
	if s := r.Shared; s != nil {
		d.field("Shared cache", fmt.Sprintf("%s; lookup %s (%s read)", s.Status, duration(s.Lookup), d.size(s.Read)))
		if s.Publish > 0 {
			d.field("Cache published", fmt.Sprintf("%s in %s (%s written)", yesNo(s.Published), duration(s.Publish), d.size(s.Written)))
		}
	} else if r.CacheHit != nil {
		d.field("Artifact cache hit", *r.CacheHit)
	}
	if r.Affinity != nil {
		d.field("Affinity plan", affinityText(r.Affinity))
		d.field("Affinity result", fmt.Sprintf("%s after %s extra wait", r.Builder, duration(r.Affinity.Waited)))
	}
	if r.Hint.Generation != "" {
		state := "existing replica (cache reuse unknown)"
		if r.ColdWorkspace {
			state = "new or unidentified replica"
		}
		d.field("Workspace state", state)
	}
	d.section("Environment")
	d.field("Builder", r.Builder)
	if r.Platform != "" {
		d.field("Platform", r.Platform)
	}
	d.field("Project", d.localPath(r.Root))
	d.field("Directory", displayArg(r.Dir))
	if r.Workspace != "" {
		d.field("Workspace", r.Workspace)
	}
	if r.Branch != "" || r.Head != "" {
		state := "clean"
		if r.Dirty {
			state = "uncommitted changes"
		}
		d.field("Git", fmt.Sprintf("%s (%s)", strings.TrimSpace(r.Branch+" "+r.Head), state))
	}
	d.section("Timings")
	d.field("Total", duration(r.Total))
	d.field("Queue", duration(r.Queue))
	for _, a := range r.Admissions {
		detail := strings.ReplaceAll(a.Status, "_", " ")
		if a.Reason != "" {
			ahead := fmt.Sprintf("%d ahead", a.Ahead)
			if a.OtherHosts > 0 {
				ahead = fmt.Sprintf("%d earlier, other submitting hosts: %d", a.Ahead, a.OtherHosts)
			}
			detail = fmt.Sprintf("%s (%d/%d slots in use, %s); last offer: %s", a.Reason, a.Used, a.Limit, ahead, detail)
		} else if a.Limit > 0 {
			detail += fmt.Sprintf(" (limit %d)", a.Limit)
		}
		if a.Failure != "" {
			detail += "; failed at " + a.Failure
		}
		d.field("Admission", a.Builder+": "+detail)
	}
	d.field("Sync", duration(r.Sync))
	d.field("Execution", duration(r.Execution))
	if u := r.Usage; u != nil && u.Wall > 0 {
		d.field("Worker setup", duration(u.Setup))
		if u.CargoSeed {
			d.field("Cargo seed", "restored")
		}
		if u.Sccache {
			d.field("sccache", "wrapper configured")
		}
		d.field("Process", fmt.Sprintf("%s, CPU %s (%.2f cores), max RSS %.1f MiB, memory pressure: %s",
			duration(u.Wall), duration(u.CPU), float64(u.CPU)/float64(u.Wall), float64(u.MaxRSS)/(1<<20), yesNo(u.Pressure)))
	}
	d.field("Retrieval", duration(r.Retrieval))
	if r.Profile {
		showProfile(d, r)
	}
	d.section("Transfers")
	d.field("Upload", d.transferSize(r.Upload))
	d.field("Download", d.transferSize(r.Download))
	for _, a := range r.Artifacts {
		d.field("Artifact", fmt.Sprintf("%s (%s)", displayArg(a.Path), d.size(a.Size)))
	}
}

func affinityText(a *build.Affinity) string {
	if a.PrimaryCost == 0 {
		return a.Reason + "; first available"
	}
	return fmt.Sprintf("%s; %s %s + queue %s vs %s %s; max extra wait %s", a.Reason, a.Primary, duration(a.PrimaryCost), duration(a.Queue), a.Fallback, duration(a.FallbackCost), duration(a.Limit))
}

func showProfile(d display, r build.Run) {
	timing, err := build.Analyze(r.Spans, r.Execution)
	if err != nil || len(r.Spans) == 0 {
		d.field("Profile", "opaque execution")
		return
	}
	d.field("Covered", timing.Covered)
	if len(timing.Path) == 0 {
		d.field("Critical path", "unknown")
	} else {
		d.field("Critical path", fmt.Sprintf("%s (declared spans %v)", timing.Critical, timing.Path))
	}
	for _, s := range r.Spans {
		text := fmt.Sprintf("%s +%s measured %s", s.Stage, s.Start, s.Duration)
		if s.Estimate > 0 {
			text += fmt.Sprintf(" estimate %s", s.Estimate)
		}
		if s.Parent != 0 {
			text += fmt.Sprintf(" parent %d", s.Parent)
		}
		if s.After != nil {
			text += fmt.Sprintf(" after %v", s.After)
		}
		d.field(fmt.Sprintf("Span %d", s.ID), text)
	}
}

func (d display) transferSize(t build.Transfer) string {
	return count(t.Files, "file") + ", " + d.size(t.Bytes)
}

func duration(d time.Duration) string {
	if d > 0 && d < time.Millisecond {
		return "<1ms"
	}
	return d.Round(time.Millisecond).String()
}

func commandLine(argv []string) string {
	args := make([]string, len(argv))
	for i, arg := range argv {
		args[i] = displayArg(arg)
	}
	return strings.Join(args, " ")
}

func displayArg(s string) string {
	if s == "" || strings.ContainsAny(s, `"' \`) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return strconv.Quote(s)
	}
	return s
}
