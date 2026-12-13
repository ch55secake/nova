package cli

import (
	"fmt"
	"io"
	"os"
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
	d := display{out: cmd.OutOrStdout()}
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
	case "succeeded":
		color = lipgloss.Green
	case "failed", "interrupted":
		color = lipgloss.Red
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func (d display) section(title string) {
	if d.width > 0 {
		_, _ = fmt.Fprintln(d.out, "\n"+d.heading(title))
	}
}

func (d display) field(label string, value any) {
	if d.width == 0 {
		_, _ = fmt.Fprintf(d.out, "%s: %v\n", label, value)
		return
	}
	const indent = 16
	text := fmt.Sprint(value)
	if d.width > indent {
		text = wrapValue(text, d.width, indent)
	}
	_, _ = fmt.Fprintf(d.out, "%-*s%s\n", indent, label, text)
}

func wrapValue(text string, width, indent int) string {
	return strings.ReplaceAll(ansi.Wrap(text, width-indent, ""), "\n", "\n"+strings.Repeat(" ", indent))
}

// Measure rendered cells, including wide characters but excluding color codes.
// The final column uses the remaining space for command previews.
func (d display) table(header []string, rows [][]string) error {
	widths := make([]int, len(header))
	for i, title := range header[:len(header)-1] {
		widths[i] = len(title)
		for _, row := range rows {
			widths[i] = max(widths[i], ansi.StringWidth(row[i]))
		}
	}
	for i, row := range append([][]string{header}, rows...) {
		var line strings.Builder
		for j, cell := range row {
			line.WriteString(cell)
			if j+1 < len(row) {
				line.WriteString(strings.Repeat(" ", widths[j]-ansi.StringWidth(cell)+2))
			}
		}
		text := line.String()
		if d.width > 0 {
			text = ansi.Truncate(text, d.width, "…")
		}
		if i == 0 {
			text = d.heading(text)
		}
		if _, err := fmt.Fprintln(d.out, text); err != nil {
			return err
		}
	}
	return nil
}

func styleHelp(root *cobra.Command) {
	plain := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		d := output(cmd)
		if d.width == 0 {
			plain(cmd, args)
			return
		}
		cmd.Println(cmd.Short + "\n")
		for line := range strings.SplitSeq(strings.TrimRight(cmd.UsageString(), "\n"), "\n") {
			if strings.HasSuffix(line, ":") && !strings.HasPrefix(line, " ") {
				line = d.heading(strings.TrimSuffix(line, ":"))
			} else if strings.HasPrefix(line, "  ") && len(line) > d.width {
				// Keep wrapped descriptions aligned with Cobra's first line.
				indent := strings.LastIndex(line, "  ") + 2
				if indent < d.width-12 {
					line = line[:indent] + wrapValue(line[indent:], d.width, indent)
				}
			}
			cmd.Println(line)
		}
	})
}
