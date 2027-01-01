package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/spf13/cobra"
)

const diagnostics = `
set -e
platform=$(uname -sm)
printf 'Platform\t%s\n' "$platform"
for tool in git rsync; do
  if ! command -v "$tool" >/dev/null; then
    echo "nova: $tool missing from remote PATH; install $tool on the builder" >&2
    exit 1
  fi
  version=$("$tool" --version)
  printf '%s\t' "$tool"
  printf '%s\n' "$version" | head -n 1
done
for tool in go cargo sccache; do
  printf '%s\t' "$tool"
  command -v "$tool" || echo "not found (optional)"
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
	data, err := ssh.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("check builder %s: %w", host, err)
	}
	d := output(cmd)
	d.field("Builder", host+" ("+d.status("reachable")+")")
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		key, value, ok := strings.Cut(line, "\t")
		if !ok {
			if err := d.line(line); err != nil {
				return err
			}
			continue
		}
		if key == "git" {
			key, value = "Git", strings.TrimPrefix(value, "git version ")
		}
		d.field(key, value)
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
	out.field("Builder", client.Host)
	out.field("Worker", fmt.Sprintf("%s %s (%s)", out.heading(action), d.Digest[:12], d.Platform))
	limit, mode := builder.JobLimit(), "fixed"
	if limit == 0 {
		limit, mode = d.Capacity.Jobs(), "auto"
		if d.Capacity.Pressure {
			mode += ", memory pressure"
		}
	}
	out.field("Max jobs", fmt.Sprintf("%d (%s, %s, %.1f GiB RAM)", limit, mode, count(int64(d.Capacity.CPUs), "CPU"), float64(d.Capacity.Memory)/(1<<30)))
	return nil
}
