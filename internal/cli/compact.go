package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
)

func compactResult(cmd *cobra.Command, r *build.Run, logs *history.Logs) error {
	// Always close and publish both logs, even if the output pipe closed.
	err := errors.Join(summarize(logs.Stdout, cmd.OutOrStdout()),
		summarize(logs.Stderr, cmd.ErrOrStderr()), logs.Close())
	if err != nil {
		return fmt.Errorf("finish compact output: %w", err)
	}
	diag := displayFor(cmd.ErrOrStderr())
	result := diag.status(r.Status)
	if r.FailedPhase != "" {
		result += " while " + r.FailedPhase
	}
	if r.ExitCode != nil && *r.ExitCode != 0 {
		result += fmt.Sprintf(" (exit %d)", *r.ExitCode)
	}
	timings := fmt.Sprintf("queue %s, sync %s, run %s", duration(r.Queue), duration(r.Sync), duration(r.Execution))
	if r.Retrieval > 0 {
		timings += ", retrieval " + duration(r.Retrieval)
	}
	diag.message("%s on %s in %s (%s)", result, r.Builder, duration(r.Total), timings)
	diag.message("full output: nova history logs %d", r.ID)
	return nil
}

// Read back the raw log so partial UTF-8, ANSI sequences and diagnostics
// split across worker messages are handled as a single line. Keep memory
// bounded even for very long lines and repeated warnings.
func summarize(file *os.File, out io.Writer) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReaderSize(file, 1024)
	type line struct {
		number int
		text   string
	}
	var highlights, tail []line
	context := 0
	for n := 1; ; n++ {
		data, more, err := reader.ReadLine()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		text := ansi.Strip(string(data))
		if more {
			text += "…"
			for more {
				_, more, err = reader.ReadLine()
				if err != nil && err != io.EOF {
					return err
				}
			}
		}
		text = strings.ToValidUTF8(text, "�")
		key := strings.ToLower(strings.TrimSpace(text))
		if key == "" || strings.HasPrefix(key, "compiling ") || strings.HasPrefix(key, "checking ") ||
			strings.HasPrefix(key, "fresh ") || strings.HasPrefix(key, "running unittests ") ||
			(strings.HasPrefix(key, "test ") && strings.HasSuffix(key, " ... ok")) {
			continue
		}
		l := line{n, text}
		tail = append(tail, l)
		if len(tail) > 10 {
			tail = tail[1:]
		}
		switch {
		case strings.HasPrefix(key, "test result:"), strings.HasPrefix(key, "finished "):
			context = 1
		case strings.Contains(key, "error:"), strings.Contains(key, "error["), strings.Contains(key, "panicked"),
			strings.Contains(key, "fail"), strings.Contains(key, "warning"), strings.HasPrefix(key, "traceback"):
			context = 6
		}
		if context > 0 {
			context--
			highlights = append(highlights, l)
			if len(highlights) > 32 {
				// Preserve the first diagnostic and the most recent context.
				highlights = append(highlights[:12], highlights[13:]...)
			}
		}
	}
	last := 0
	for _, l := range append(highlights, tail...) {
		if l.number <= last {
			continue
		}
		if _, err := fmt.Fprintln(out, l.text); err != nil {
			return err
		}
		last = l.number
	}
	return nil
}
