package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
)

// Dispatch runs before Cobra so local commands never load builder configuration.
// Remove the shims even for explicit Nova invocations (e.g. provider hooks).
func Dispatch(ctx context.Context, argv []string) ([]string, error) {
	dir := os.Getenv("NOVA_AGENT_BIN")
	tool := filepath.Base(argv[0])
	shim := slices.Contains(tools, tool)
	if dir == "" && !shim {
		return argv[1:], nil
	}
	path := filepath.SplitList(os.Getenv("PATH"))
	path = slices.DeleteFunc(path, func(entry string) bool { return dir != "" && entry == dir })
	if err := os.Setenv("PATH", strings.Join(path, string(os.PathListSeparator))); err != nil {
		return nil, err
	}
	if err := os.Unsetenv("NOVA_AGENT_BIN"); err != nil {
		return nil, err
	}
	if !shim {
		return argv[1:], nil
	}
	args := append([]string{tool}, argv[1:]...)
	if session := history.SessionID(); session != "" {
		d := Classify(args)
		root, _ := os.Getwd()
		status := "local"
		if r, err := workspace.DiscoverRouting(ctx, "."); err == nil {
			root = r.Root
			if d.Remote {
				enabled, _, err := r.Status()
				if err != nil {
					return nil, err
				}
				if enabled {
					return remoteArgs(d, args)
				}
				status = "skipped"
			}
		} else if d.Remote {
			status = "skipped"
		}
		// Monitoring must not change a local tool's output or exit status.
		_ = history.RecordLocal(session, root, tool, status)
	}
	exe, err := exec.LookPath(tool)
	if err != nil {
		return nil, fmt.Errorf("local %s: %w", tool, err)
	}
	if sameExecutable(exe) {
		return nil, fmt.Errorf("recursive %s shim: remove duplicate Nova entries from PATH", tool)
	}
	return nil, syscall.Exec(exe, args, os.Environ())
}

func sameExecutable(path string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	a, err := os.Stat(exe)
	if err != nil {
		return false
	}
	b, err := os.Stat(path)
	return err == nil && os.SameFile(a, b)
}

func remoteArgs(d Decision, args []string) ([]string, error) {
	out := []string{"run"}
	if d.Compact {
		out = append(out, "--compact")
	}
	if d.Artifact != "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		relative, err := workspace.RelativeOutput(cwd, d.Artifact)
		if err != nil {
			return nil, err
		}
		out = append(out, "--artifact", relative)
	}
	return append(append(out, "--"), args...), nil
}
