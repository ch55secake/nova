package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/resonance"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func exportAlias(id, name string) string {
	if resonance.ValidAlias(name) {
		return name
	}
	if len(id) < 12 {
		return ""
	}
	return "repo-" + id[:12]
}

func exportControls() []*cobra.Command {
	var alias string
	var builders, global bool
	control := func(cmd *cobra.Command, _ []string) error {
		repo := history.GlobalExport
		var name string
		if !global {
			r, err := workspace.DiscoverRouting(cmd.Context(), ".")
			if err != nil {
				return err
			}
			repo = r.RepositoryID
			name = exportAlias(repo, r.RepositoryName)
		}
		store, err := history.Open()
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		switch cmd.Name() {
		case "enable":
			if global {
				alias = history.GlobalExport
			} else if !resonance.ValidAlias(alias) {
				return fmt.Errorf("specify a registered project alias with --as")
			}
			err = store.SetExport(repo, alias, builders)
		case "disable":
			err = store.SetExport(repo, "", false)
		case "inherit":
			err = store.InheritExport(repo)
		case "flush":
			err = flushExports(cmd.Context(), store, repo, false)
		}
		if err != nil {
			return err
		}
		c, err := store.ExportConfig(repo)
		if err != nil {
			return err
		}
		d := output(cmd)
		if global {
			if d.width == 0 {
				cmd.Printf("Global automatic export: %t (include builders: %t)\n", c.Alias != "", c.Builders)
				return nil
			}
			d.field("Global export", c.Alias != "")
			d.field("Include builders", c.Builders)
			return nil
		}
		if c.Inherited {
			if c.Alias == "" {
				c.Alias = name
			}
			d.field("Source", "Global default")
		}
		if c.Alias == "" {
			d.field("Automatic export", "disabled")
		} else {
			d.field("Automatic export", c.Alias)
			d.field("Include builders", c.Builders)
			d.field("Pending uploads", c.Pending)
		}
		return nil
	}
	enable := &cobra.Command{Use: "enable", Short: "Export future builds from this repository and its worktrees", Args: cobra.NoArgs, RunE: control}
	enable.Flags().StringVar(&alias, "as", "", "registered Resonance project `ALIAS`")
	enable.Flags().BoolVar(&global, "global", false, "export all Git repositories using primary checkout names as aliases")
	enable.MarkFlagsMutuallyExclusive("as", "global")
	enable.Flags().BoolVar(&builders, "include-builders", false, "include registered builder aliases")
	disable := &cobra.Command{Use: "disable", Short: "Exclude this repository and discard pending uploads", Args: cobra.NoArgs, RunE: control}
	disable.Flags().BoolVar(&global, "global", false, "turn off the default, keeping explicit repository settings")
	status := &cobra.Command{Use: "status", Short: "Show automatic export settings and queue size", Args: cobra.NoArgs, RunE: control}
	status.Flags().BoolVar(&global, "global", false, "show the default for all Git repositories")
	return []*cobra.Command{
		enable, disable, status,
		{Use: "inherit", Short: "Remove this repository's override and follow the global default", Args: cobra.NoArgs, RunE: control},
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
			return drainExports(cmd.Context(), args[0], func() error {
				return flushExports(cmd.Context(), store, args[0], true)
			})
		}},
	}
}

func finishHistory(store *history.Store, run *build.Run) error {
	repo := run.RepositoryID
	queued, err := store.SaveAndQueue(run, exportAlias(repo, run.RepositoryName))
	if err != nil || !queued || len(repo) != 64 || !resonance.ValidAlias(repo) || wakeExport(repo) {
		_ = store.Close()
		return err
	}

	// The queue is committed. Overlap SQLite's final checkpoint with
	// launching the detached worker, and finish both before returning.
	var closing sync.WaitGroup
	closing.Go(func() { _ = store.Close() })
	startExport(repo)
	closing.Wait()
	return nil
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
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer func() { _ = null.Close() }()
	p, err := os.StartProcess(exe, []string{exe, "history", "export", "drain", repo}, &os.ProcAttr{
		Dir:   "/",
		Files: []*os.File{null, null, null},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err == nil {
		_ = p.Release()
	}
}

func flushExports(ctx context.Context, store *history.Store, repo string, background bool) error {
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
		n, err := store.ExportBatch(repo, func(runs []build.Run, c history.ExportConfig, w history.ExportWindow) error {
			if background {
				return resonance.SendQueued(ctx, runs, c.Alias, c.Builders, c.Pending, w.SinceMS, w.Failures)
			}
			_, err := resonance.Send(ctx, runs, c.Alias, c.Builders)
			return err
		})
		if err != nil || n == 0 {
			return err
		}
	}
}
