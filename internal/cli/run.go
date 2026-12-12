package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ch55secake/nova/internal/remote"
	"github.com/spf13/cobra"
)

// ExitCode propagates a remote failure without printing an extra diagnostic.
type ExitCode int

func (code ExitCode) Error() string {
	return fmt.Sprintf("command exited with status %d", code)
}

func runCommand(cmd *cobra.Command, host string, argv []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	dir, err := relativeDir(cwd)
	if err != nil {
		return err
	}
	client := remote.SSH{Host: host, Stderr: cmd.ErrOrStderr()}
	code, err := client.Run(cmd.Context(), argv, dir, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitCode(code)
	}
	return nil
}

func relativeDir(cwd string) (string, error) {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{"nova.toml", ".git"} {
			if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
				return filepath.Rel(dir, cwd)
			} else if !os.IsNotExist(err) {
				return "", err
			}
		}
		if dir == filepath.Dir(dir) {
			return ".", nil
		}
	}
}
