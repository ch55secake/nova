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
	"github.com/spf13/cobra"
)

func historyCommand(builder *string) *cobra.Command {
	var filter history.Filter
	list := &cobra.Command{
		Use: "history", Short: "List recent local builds", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if filter.Limit < 1 {
				return fmt.Errorf("--limit must be positive")
			}
			store, err := history.Open()
			if err != nil {
				return fmt.Errorf("open build history: %w", err)
			}
			defer func() { _ = store.Close() }()
			filter.Builder = *builder
			runs, err := store.List(filter)
			if err != nil {
				return fmt.Errorf("list builds: %w", err)
			}
			if len(runs) == 0 {
				cmd.Println("No builds found.")
				return nil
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
	list.Flags().StringVar(&filter.Project, "project", "", "filter by project directory name")
	list.Flags().IntVarP(&filter.Limit, "limit", "n", 20, "maximum number of builds to show")
	list.AddCommand(&cobra.Command{
		Use: "show ID", Short: "Show a build's timings, transfers and result", Args: cobra.ExactArgs(1),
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
				return err
			}
			showBuild(cmd, r)
			return nil
		},
	})
	return list
}

func showBuild(cmd *cobra.Command, r build.Run) {
	cmd.Printf("Build: %d\nStarted: %s\nStatus: %s\n", r.ID, r.Started.Format(time.RFC3339), r.Status)
	if r.FailedPhase != "" {
		cmd.Printf("Failure phase: %s\n", r.FailedPhase)
	}
	if r.ExitCode != nil {
		cmd.Printf("Command exit: %d\n", *r.ExitCode)
	}
	cmd.Printf("Command: %s\nBuilder: %s\n", commandLine(r.Argv), r.Builder)
	if r.Platform != "" {
		cmd.Printf("Platform: %s\n", r.Platform)
	}
	cmd.Printf("Project: %s\nDirectory: %s\n", displayArg(r.Root), displayArg(r.Dir))
	if r.Workspace != "" {
		cmd.Printf("Workspace: %s\n", r.Workspace)
	}
	if r.Branch != "" || r.Head != "" {
		cmd.Printf("Git: %s (dirty: %t)\n", strings.TrimSpace(r.Branch+" "+r.Head), r.Dirty)
	}
	cmd.Printf("Total: %s\nQueue: %s\nSync: %s\nExecution: %s\nRetrieval: %s\n",
		duration(r.Total), duration(r.Queue), duration(r.Sync), duration(r.Execution), duration(r.Retrieval))
	cmd.Printf("Upload: %s\nDownload: %s\n", transferSize(r.Upload), transferSize(r.Download))
	for _, a := range r.Artifacts {
		cmd.Printf("Artifact: %s (%d bytes)\n", displayArg(a.Path), a.Size)
	}
}

func transferSize(t build.Transfer) string {
	unit := "files"
	if t.Files == 1 {
		unit = "file"
	}
	return fmt.Sprintf("%d %s, %d bytes", t.Files, unit, t.Bytes)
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
