package cli

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/remote"
)

func TestCompactFailureAndReplay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var out, diagnostics bytes.Buffer
	cmd := New("test")
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostics)
	r := &build.Run{Started: time.Now(), Builder: "mac-builder", Argv: []string{"cargo", "test"}}
	stdout := strings.Repeat("test sample ... ok\n", 2000) + "test result: FAILED. 1 failed\n"
	stderr := "\x1b[31mwarning:\x1b[0m unused\n --> src/a.rs:2\n" +
		strings.Repeat("   Compiling crate\n", 2000) + strings.Repeat("z", 1<<20) +
		"\nerror[E1234]: broken\n" + strings.Repeat("detail\n", 80) + "last diagnostic\xff"
	err := (runOptions{compact: true}).observe(cmd, r, func(streams remote.Streams) error {
		if err := r.Enter(build.Running); err != nil {
			return err
		}
		if _, err := streams.Stdout.Write([]byte(stdout)); err != nil {
			return err
		}
		for _, part := range []string{stderr[:3], stderr[3:]} {
			if _, err := streams.Stderr.Write([]byte(part)); err != nil {
				return err
			}
		}
		r.ExitCode = new(101)
		return ExitCode(101)
	})
	if err != ExitCode(101) || out.String() != "test result: FAILED. 1 failed\n" {
		t.Fatalf("result %v, stdout %.200q", err, out.String())
	}
	summary := diagnostics.String()
	for _, want := range []string{"warning: unused", "src/a.rs:2", "error[E1234]", "last diagnostic", "exit 101", "history logs 1"} {
		if !strings.Contains(summary, want) {
			t.Errorf("missing %q from %.200q", want, summary)
		}
	}
	if len(summary) > 2048 || strings.Contains(summary, "Compiling") || strings.Contains(summary, "\x1b") {
		t.Errorf("unexpected summary: %.200q", summary)
	}
	out.Reset()
	diagnostics.Reset()
	cmd.SetArgs([]string{"--config", filepath.Join(home, "config.toml"), "history", "logs", fmt.Sprint(r.ID)})
	if err := cmd.Execute(); err != nil || out.String() != stdout || diagnostics.String() != stderr {
		t.Fatalf("replay did not preserve streams: %v (%d stdout, %d stderr)", err, out.Len(), diagnostics.Len())
	}
}

func TestCompactConflictsWithJSON(t *testing.T) {
	for _, args := range [][]string{{"--compact", "--json", "make"}, {"run", "--json", "--compact", "--", "make"}} {
		out, err := run(filepath.Join(t.TempDir(), "config.toml"), args...)
		if err == nil || !strings.Contains(err.Error(), "--compact") {
			t.Fatalf("expected conflicting flags, got %v", err)
		}
		readEvents(t, out)
	}
}
