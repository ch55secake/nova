package cli

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/history"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
)

func sessionsCommand(builder *string) *cobra.Command {
	var f history.Filter
	var live bool
	cmd := &cobra.Command{
		Use: "sessions", Short: "Show active builds and recent session activity", Args: cobra.NoArgs,
		Example: "  nova sessions --live\n  nova sessions --since 1h",
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.Builder = *builder
			d := output(cmd)
			watch := live && d.width > 0
			var frame bytes.Buffer
			if watch {
				d.out = &frame
			}
			for {
				events, err := history.Observations(f, live)
				if err != nil {
					return fmt.Errorf("read session activity: %w", err)
				}
				if err := d.sessions(events, live); err != nil || !watch {
					return err
				}
				if _, err := fmt.Fprint(cmd.OutOrStdout(), "\033[H\033[J", frame.String()); err != nil {
					return err
				}
				frame.Reset()
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(time.Second):
				}
			}
		},
	}
	sinceFlag(cmd, &f)
	cmd.Flags().BoolVar(&live, "live", false, "show active builds only; refresh every second on a terminal")
	cmd.Flags().IntVarP(&f.Limit, "limit", "n", 100, "consider at most `N` matching observations")
	cmd.Flags().StringVar(&f.Project, "project", "", "filter by project directory `NAME`")
	return cmd
}

func (d display) sessions(events []history.Observation, live bool) error {
	if len(events) == 0 {
		if live {
			return d.line("No active builds.")
		}
		return d.line("No matching session activity.")
	}
	// Keep concurrent builds visible. An incidental local tool query should
	// never hide the last remote result from the same checkout.
	type key struct {
		session, root string
		local         bool
	}
	seen := map[key]bool{}
	var rows [][]string
	for _, e := range events {
		k := key{e.Session, e.Root, e.ID == 0}
		if !e.Active && seen[k] {
			continue
		}
		seen[k] = true
		builder, queue, execution := "—", "—", "—"
		ref := e.Tool
		if e.ID != 0 {
			builder = cmp.Or(e.Builder, "—")
			queue, execution = duration(e.Queue), duration(e.Execution)
			ref = "#" + strconv.FormatInt(e.ID, 10)
		}
		project := displayArg(e.Project)
		if d.width > 0 {
			project = ansi.Truncate(project, 16, "…")
		}
		if live && d.width > 0 {
			rows = append(rows, []string{ref, d.status(e.Status), builder, project, duration(e.Total), e.Session, queue, execution})
		} else {
			rows = append(rows, []string{e.Session, project, d.status(e.Status), builder, ref, queue, execution, e.Started.Format("01-02 15:04")})
		}
	}
	if live && d.width > 0 {
		header := []string{"Build", "Status", "Builder", "Worktree", "Elapsed", "Session", "Queue", "Execution"}
		return d.table(header, rows, "Queue", "Execution", "Session", "Worktree", "Elapsed")
	}
	header := []string{"Session", "Worktree", "Status", "Builder", "Build/tool", "Queue", "Execution", "Started"}
	return d.table(header, rows, "Queue", "Execution", "Started", "Worktree", "Builder")
}

func (d display) sessionStats(events []history.Observation) error {
	if len(events) == 0 {
		return d.line("No matching session activity.")
	}
	type summary struct {
		session          string
		counts           map[string]int
		queue, execution []time.Duration
		hits, probes     int
	}
	var ordered []*summary
	groups := map[string]*summary{}
	for _, e := range events {
		s := groups[e.Session]
		if s == nil {
			s = &summary{session: e.Session, counts: make(map[string]int)}
			groups[e.Session] = s
			ordered = append(ordered, s)
		}
		status := e.Status
		if e.Active {
			status = "active"
		}
		s.counts[status]++
		if status == "succeeded" {
			s.queue = append(s.queue, e.Queue)
			s.execution = append(s.execution, e.Execution)
		}
		if e.CacheHit != nil {
			s.probes++
			if *e.CacheHit {
				s.hits++
			}
		}
	}
	for _, s := range ordered {
		var totals []string
		for _, status := range []string{"active", "succeeded", "failed", "cancelled", "interrupted", "local", "skipped"} {
			if n := s.counts[status]; n != 0 {
				totals = append(totals, fmt.Sprintf("%d %s", n, d.status(status)))
			}
		}
		if err := d.line(d.heading(s.session) + "  " + strings.Join(totals, ", ")); err != nil {
			return err
		}
		var metrics []string
		if len(s.queue) > 0 {
			slices.Sort(s.queue)
			slices.Sort(s.execution)
			metrics = append(metrics, fmt.Sprintf("Median queue %s, execution %s", duration(median(s.queue)), duration(median(s.execution))))
		}
		if s.probes > 0 {
			metrics = append(metrics, fmt.Sprintf("Artifact cache %d/%d hits", s.hits, s.probes))
		}
		if len(metrics) > 0 {
			if err := d.line("  " + strings.Join(metrics, "  ")); err != nil {
				return err
			}
		}
	}
	return nil
}
