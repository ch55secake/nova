package cli

import (
	"fmt"
	"os"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

// ExitCode propagates a remote failure without printing an extra diagnostic.
type ExitCode int

func (code ExitCode) Error() string {
	return fmt.Sprintf("command exited with status %d", code)
}

func runCommand(cmd *cobra.Command, builder config.Builder, argv []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, source, err := workspace.Scan(cmd.Context(), cwd)
	if err != nil {
		return fmt.Errorf("scan working tree: %w", err)
	}
	client := remote.SSH{Host: builder.Host, Stderr: cmd.ErrOrStderr()}
	code, err := client.Run(cmd.Context(), argv, root, source, builder.MaxJobs, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitCode(code)
	}
	return nil
}
