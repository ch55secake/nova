package cli

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

type display struct {
	out   io.Writer
	width int // zero preserves the original plain output
	color bool
}

func output(cmd *cobra.Command) display {
	return displayFor(cmd.OutOrStdout())
}

// stdout and stderr may be redirected independently.
func displayFor(out io.Writer) display {
	d := display{out: out}
	if f, ok := d.out.(*os.File); ok && os.Getenv("TERM") != "dumb" && term.IsTerminal(f.Fd()) {
		d.width, _, _ = term.GetSize(f.Fd())
		if d.width <= 0 {
			d.width = 80
		}
		d.color = os.Getenv("NO_COLOR") == ""
	}
	return d
}

func (d display) heading(s string) string {
	if !d.color {
		return s
	}
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Cyan).Render(s)
}

func (d display) status(s string) string {
	if !d.color {
		return s
	}
	color := lipgloss.Yellow
	switch s {
	case "succeeded", "enabled", "reachable", "warm":
		color = lipgloss.Green
	case "failed", "interrupted", "expired or incomplete":
		color = lipgloss.Red
	case "running", "syncing", "retrieving", "preparing", "active":
		color = lipgloss.Cyan
	case "local", "skipped", "idle", "disabled":
		return s
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func (d display) section(title string) {
	if d.width > 0 {
		_ = d.line("\n" + d.heading(title))
	}
}

func (d display) line(text string) error {
	if d.width > 0 && ansi.StringWidth(text) > d.width {
		text = ansi.Wrap(text, d.width, "")
	}
	_, err := fmt.Fprintln(d.out, text)
	return err
}

func (d display) message(format string, args ...any) {
	_ = d.line("nova: " + fmt.Sprintf(format, args...))
}

func (d display) localPath(path string) string {
	if d.width > 0 {
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(path, home+"/") {
			path = "~" + path[len(home):]
		}
	}
	return displayArg(path)
}

func (d display) field(label string, value any) {
	_ = d.writeField(label, value)
}

func (d display) writeField(label string, value any) error {
	if d.width == 0 {
		_, err := fmt.Fprintf(d.out, "%s: %v\n", label, value)
		return err
	}
	if b, ok := value.(bool); ok {
		value = yesNo(b)
	}
	text := fmt.Sprint(value)
	if d.width < 40 {
		return d.line(label + ": " + text)
	}
	n := ansi.StringWidth(label)
	indent := max(20, n+2)
	prefix := label + strings.Repeat(" ", indent-n)
	// Put long paths and identifiers on their own line so they can be copied.
	if d.width-indent < 12 || (!strings.Contains(text, " ") && ansi.StringWidth(text) > d.width-indent) {
		indent = 2
		prefix = ansi.Wrap(label+":", d.width, "") + "\n" + strings.Repeat(" ", indent)
	}
	_, err := fmt.Fprintln(d.out, prefix+wrapValue(text, d.width, indent))
	return err
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func count(n int64, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// Keep exact byte counts in redirected history and avoid rounding small
// workspaces down to zero in storage reports.
func (d display) size(n int64) string {
	if d.width == 0 || n < 1024 {
		return count(n, "byte")
	}
	size := float64(n)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		size /= 1024
		if size < 1024 {
			return fmt.Sprintf("%.2f %s", size, unit)
		}
	}
	return count(n, "byte")
}

func wrapValue(text string, width, indent int) string {
	if ansi.StringWidth(text) <= width-indent && !strings.Contains(text, "\n") {
		return text
	}
	return strings.ReplaceAll(ansi.Wrap(text, width-indent, ""), "\n", "\n"+strings.Repeat(" ", indent))
}

func columnWidth(title string, rows [][]string, i int) int {
	width := ansi.StringWidth(title)
	for _, row := range rows {
		width = max(width, ansi.StringWidth(row[i]))
	}
	return width
}

// Drop optional columns in priority order, then stack records if the essential
// columns still don't fit. Never cut off the right-hand side of a result.
func (d display) table(header []string, rows [][]string, optional ...string) error {
	widths := make([]int, len(header))
	cols := make([]int, len(header))
	total := 2 * (len(header) - 1)
	for i, title := range header {
		cols[i] = i
		widths[i] = columnWidth(title, rows, i)
		total += widths[i]
	}
	if d.width > 0 {
		for _, title := range optional {
			if total <= d.width {
				break
			}
			if j := slices.IndexFunc(cols, func(i int) bool { return header[i] == title }); j >= 0 {
				total -= widths[cols[j]] + 2
				cols = slices.Delete(cols, j, j+1)
			}
		}
		if total > d.width {
			return d.records(header, rows, cols)
		}
	}
	for i, row := range append([][]string{header}, rows...) {
		var line strings.Builder
		for j, col := range cols {
			cell := row[col]
			line.WriteString(cell)
			if j+1 < len(cols) {
				line.WriteString(strings.Repeat(" ", widths[col]-ansi.StringWidth(cell)+2))
			}
		}
		text := line.String()
		if i == 0 {
			text = d.heading(text)
		}
		if _, err := fmt.Fprintln(d.out, text); err != nil {
			return err
		}
	}
	return nil
}

func (d display) records(header []string, rows [][]string, cols []int) error {
	for i, row := range rows {
		if i > 0 {
			if err := d.line(""); err != nil {
				return err
			}
		}
		for _, col := range cols {
			if err := d.writeField(strings.TrimSpace(header[col]), row[col]); err != nil {
				return err
			}
		}
	}
	return nil
}

func styleHelp(root *cobra.Command) {
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w; run %s --help", err, cmd.CommandPath())
	})
	plain := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		d := output(cmd)
		if d.width == 0 {
			plain(cmd, args)
			return
		}
		_ = d.line(cmp.Or(cmd.Long, cmd.Short))
		cmd.Println()
		for line := range strings.SplitSeq(strings.TrimRight(cmd.UsageString(), "\n"), "\n") {
			if strings.HasSuffix(line, ":") && !strings.HasPrefix(line, " ") {
				line = d.heading(strings.TrimSuffix(line, ":"))
			}
			if ansi.StringWidth(line) <= d.width {
				cmd.Println(line)
				continue
			}
			if strings.HasPrefix(line, "  ") {
				// Keep wrapped descriptions aligned with Cobra's first line.
				indent := strings.LastIndex(line, "  ") + 2
				if indent > 2 && indent > d.width-16 {
					_ = d.line(strings.TrimRight(line[:indent], " "))
					line, indent = "    "+line[indent:], 4
				}
				cmd.Println(line[:indent] + wrapValue(line[indent:], d.width, indent))
				continue
			}
			_ = d.line(line)
		}
	})
}
