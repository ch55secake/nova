package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

// ExitCode propagates a remote failure without printing an extra diagnostic.
type ExitCode int

func (code ExitCode) Error() string {
	return fmt.Sprintf("command exited with status %d", code)
}

func runCommand(cmd *cobra.Command, name string, builder config.Builder, argv, artifacts []string, noArtifacts bool) (err error) {
	run := &build.Run{Started: time.Now(), Builder: name, Argv: argv}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	run.Root, run.Project, run.Dir = cwd, filepath.Base(cwd), "."
	store, historyErr := history.Open()
	if historyErr == nil {
		defer func() { _ = store.Close() }()
		run.OnChange = func(r *build.Run) {
			historyErr = store.Save(r)
		}
	}
	defer func() {
		run.Finish(cmd.Context(), err, errors.Is(err, remote.ErrInterrupted))
		if historyErr != nil {
			cmd.PrintErrf("nova: record build history: %v\n", historyErr)
		}
	}()
	run.Enter(build.Preparing)
	project, err := workspace.Scan(cmd.Context(), cwd)
	if err != nil {
		return fmt.Errorf("scan working tree: %w", err)
	}
	run.Root, run.Project, run.Dir = project.Root, filepath.Base(project.Root), project.Source.Dir
	run.Workspace = project.Source.ID
	run.Head, run.Branch, run.Dirty = project.Source.Head, project.Branch, project.Dirty
	outputs, err := project.Outputs(argv, artifacts, noArtifacts)
	if err != nil {
		return err
	}
	client := remote.SSH{Host: builder.Host, Stderr: cmd.ErrOrStderr()}
	code, err := client.Run(cmd.Context(), run, project.Source, outputs, builder.MaxJobs, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitCode(code)
	}
	return nil
}
