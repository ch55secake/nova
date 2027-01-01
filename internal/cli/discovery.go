package cli

import (
	"bytes"
	"os"
	"slices"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/discovery"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

// Drain oversized metadata without ever scheduling from a partial inventory.
type inventory struct {
	data     bytes.Buffer
	overflow bool
}

func (w *inventory) Write(p []byte) (int, error) {
	if w.overflow || len(p) > 8<<20-w.data.Len() {
		w.overflow = true
		return len(p), nil
	}
	return w.data.Write(p)
}

func discoverShards(cmd *cobra.Command, c *config.Config, p *workspace.Project, hosts []shardHost, args []string, plan bool) error {
	primary := hosts[0]
	hosts = slices.DeleteFunc(hosts, func(h shardHost) bool { return h.platform != primary.platform })
	for i := range hosts {
		hosts[i].builder.Fallback = ""
	}
	fallback := func(reason string) error {
		displayFor(cmd.ErrOrStderr()).message("%s; keeping the original command", reason)
		return runGroups(cmd, c, p, hosts[:1], []discovery.Group{{ID: "original", Argv: args}}, plan)
	}
	adapter := discovery.Match(args)
	if adapter == nil {
		return fallback("unsupported test selection")
	}
	balance, _ := cmd.Flags().GetBool("balance")
	if len(hosts) == 1 && balance && !plan {
		return fallback("only one compatible builder")
	}
	stage, err := os.MkdirTemp("", "nova-discovery-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := freezeGraph(cmd.Context(), p, stage); err != nil {
		return err
	}
	start := time.Now()
	var groups []discovery.Group
	for i, h := range hosts {
		found, err := probeGroups(cmd, p, h, adapter)
		if cmd.Context().Err() != nil {
			return cmd.Context().Err()
		}
		if err != nil {
			return fallback("test discovery on " + h.name + " failed: " + err.Error())
		}
		if len(found) < 2 || len(found) > discovery.MaxGroups {
			return fallback("no safe partition")
		}
		if i > 0 && !slices.EqualFunc(groups, found, func(a, b discovery.Group) bool { return a.ID == b.ID }) {
			return fallback("builder inventories differ")
		}
		groups = found
		if adapter.OneLane {
			hosts[i].slots = 1
		}
	}
	if len(hosts) == 1 && balance {
		displayFor(cmd.ErrOrStderr()).message("only one compatible builder; the test command will run as a single shard")
	}
	cmd.PrintErrf("nova: discovered %d groups in %s\n", len(groups), duration(time.Since(start)))
	return runGroups(cmd, c, p, hosts, groups, plan)
}

func probeGroups(cmd *cobra.Command, p *workspace.Project, h shardHost, a *discovery.Adapter) ([]discovery.Group, error) {
	var out inventory
	child := &cobra.Command{}
	child.SetContext(cmd.Context())
	child.SetOut(&out)
	child.SetErr(cmd.ErrOrStderr())
	opts := runOptions{snapshot: p, noArtifacts: true}
	if err := opts.runCommand(child, h.name, h.builder, config.Builder{}, a.Probe); err != nil || out.overflow {
		return nil, err
	}
	return a.Groups(out.data.Bytes()), nil
}
