package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/ch55secake/nova/internal/remote"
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
	client := remote.SSH{Host: host, Stderr: cmd.ErrOrStderr()}
	ssh := client.Command(ctx, diagnostics)
	ssh.Stdout = cmd.OutOrStdout()
	if err := ssh.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("check builder %s: %w", host, err)
	}
	return nil
}

func deploy(cmd *cobra.Command, host string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
	defer cancel()
	client := remote.SSH{Host: host, Stderr: cmd.ErrOrStderr()}
	d, err := client.Deploy(ctx)
	if err != nil {
		return err
	}
	action := "Installed"
	if d.Reused {
		action = "Reused"
	}
	cmd.Printf("%s %s worker %s on %s\n", action, d.Platform, d.Digest[:12], host)
	return nil
}
