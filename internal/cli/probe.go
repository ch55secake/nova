package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/ch55secake/nova/internal/config"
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
for tool in go cargo sccache; do
  command -v "$tool" || echo "$tool not found (optional)"
done
`

func probe(cmd *cobra.Command, b config.Builder) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
	defer cancel()
	client := remote.SSH{Host: b.Host, Routes: b.Routes, Stderr: cmd.ErrOrStderr()}
	if len(client.Routes) > 0 {
		if _, err := client.Detect(ctx); err != nil {
			return err
		}
	}
	host := client.Host
	ssh := client.Command(ctx, diagnostics)
	if d := output(cmd); d.width > 0 {
		cmd.Println(d.heading("Checking " + host))
	}
	ssh.Stdout = cmd.OutOrStdout()
	if err := ssh.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("check builder %s: %w", host, err)
	}
	return nil
}

func deploy(cmd *cobra.Command, builder config.Builder) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
	defer cancel()
	client := remote.SSH{Host: builder.Host, Routes: builder.Routes, Stderr: cmd.ErrOrStderr()}
	d, err := client.Deploy(ctx)
	if err != nil {
		return err
	}
	action := "Installed"
	if d.Reused {
		action = "Reused"
	}
	out := output(cmd)
	cmd.Printf("%s %s worker %s on %s\n", out.heading(action), d.Platform, d.Digest[:12], client.Host)
	limit, mode := builder.JobLimit(), "fixed"
	if limit == 0 {
		limit, mode = d.Capacity.Jobs(), "auto"
		if d.Capacity.Pressure {
			mode += ", memory pressure"
		}
	}
	out.field("Max jobs", fmt.Sprintf("%d (%s, %d CPUs, %.1f GiB RAM)", limit, mode, d.Capacity.CPUs, float64(d.Capacity.Memory)/(1<<30)))
	return nil
}
