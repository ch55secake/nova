package cli

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/spf13/cobra"
)

const diagnostics = `
set -e
uname -sm
for tool in git rsync; do
  if ! command -v "$tool" >/dev/null; then
    echo "$tool missing from remote PATH" >&2
    exit 1
  fi
  version=$("$tool" --version)
  printf '%s\n' "$version" | head -n 1
done
for tool in go cargo; do
  command -v "$tool" || echo "$tool not found (optional)"
done
`

func probe(cmd *cobra.Command, host string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
	defer cancel()
	ssh := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "--", host, diagnostics)
	ssh.Stdout = cmd.OutOrStdout()
	ssh.Stderr = cmd.ErrOrStderr()
	if err := ssh.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("check builder %s: %w", host, err)
	}
	return nil
}
