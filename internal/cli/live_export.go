package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/resonance"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func exportControls() []*cobra.Command {
	var alias string
	var builders bool
	control := func(cmd *cobra.Command, _ []string) error {
		r, err := workspace.DiscoverRouting(cmd.Context(), ".")
		if err != nil {
			return err
		}
		store, err := history.Open()
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		switch cmd.Name() {
		case "enable":
			if !resonance.ValidAlias(alias) {
				return fmt.Errorf("specify a registered project alias with --as")
			}
			err = store.SetExport(r.RepositoryID, alias, builders)
		case "disable":
			err = store.SetExport(r.RepositoryID, "", false)
		case "flush":
			err = flushExports(cmd.Context(), store, r.RepositoryID)
		}
		if err != nil {
			return err
		}
		c, err := store.ExportConfig(r.RepositoryID)
		if err != nil {
			return err
		}
		if c.Alias == "" {
			cmd.Println("Automatic export disabled.")
		} else {
			cmd.Printf("Automatic export: %s (include builders: %t, pending: %d)\n", c.Alias, c.Builders, c.Pending)
		}
		return nil
	}
	enable := &cobra.Command{Use: "enable", Short: "Export future builds from this repository and its worktrees", Args: cobra.NoArgs, RunE: control}
	enable.Flags().StringVar(&alias, "as", "", "registered Resonance project alias (required)")
	enable.Flags().BoolVar(&builders, "include-builders", false, "include registered builder aliases")
	return []*cobra.Command{
		enable,
		{Use: "disable", Short: "Stop automatic export and discard pending uploads", Args: cobra.NoArgs, RunE: control},
		{Use: "status", Short: "Show automatic export settings and queue size", Args: cobra.NoArgs, RunE: control},
		{Use: "flush", Short: "Retry pending uploads for this repository", Args: cobra.NoArgs, RunE: control},
		{Use: "drain ID", Hidden: true, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			if len(args[0]) != 64 || !resonance.ValidAlias(args[0]) {
				return fmt.Errorf("invalid repository ID")
			}
			store, err := history.Open()
			if err != nil {
				return err
			}
			defer func() { _ = store.Close() }()
			return flushExports(cmd.Context(), store, args[0])
		}},
	}
}

// A CLI process exits immediately after a build. A goroutine would be lost;
// detach a short-lived worker with no inherited terminal or output streams.
func startExport(repo string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "history", "export", "drain", repo)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

func flushExports(ctx context.Context, store *history.Store, repo string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(home, ".nova", "export-"+repo+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot acquire export lock: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		n, err := store.ExportBatch(repo, func(runs []build.Run, c history.ExportConfig) error {
			_, err := resonance.Send(ctx, runs, c.Alias, c.Builders)
			return err
		})
		if err != nil || n == 0 {
			return err
		}
	}
}
