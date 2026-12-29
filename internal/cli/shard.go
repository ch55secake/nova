package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/discovery"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type shardHost struct {
	name     string
	platform string
	builder  config.Builder
	slots    int
}

type shardResult struct {
	run build.Run
	err error
}

// Resolve only the selected builder and its direct fallback. Explicit pins
// already clear Fallback. Check the workload's executable before admitting work.
func shardHosts(cmd *cobra.Command, resolve resolver, c *config.Config, requirements workspace.Requirements) ([]shardHost, error) {
	name, b, err := resolve()
	if err != nil {
		return nil, err
	}
	names := []string{name}
	if b.Fallback != "" {
		names = append(names, b.Fallback)
	}
	candidates := make([]shardHost, len(names))
	var wg sync.WaitGroup
	var mu sync.Mutex
	diag := remote.LockedWriter(&mu, cmd.ErrOrStderr())
	for i, n := range names {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
			defer cancel()
			builder := c.Builders[n]
			client := remote.SSH{Multiplex: true, Host: builder.Host, Routes: builder.Routes, Requirements: requirements, Stderr: diag}
			d, err := client.Deploy(ctx)
			if err != nil {
				_, _ = fmt.Fprintf(diag, "nova: skipping %s: %v\n", n, err)
				return
			}
			slots := builder.JobLimit()
			if slots == 0 {
				slots = d.Capacity.Jobs()
			}
			candidates[i] = shardHost{name: n, platform: d.Platform, builder: builder, slots: slots}
		})
	}
	wg.Wait()
	hosts := availableShardHosts(candidates)
	if len(hosts) == 0 {
		return nil, fmt.Errorf("no compatible builder for %v", requirements.Tools)
	}
	return hosts, nil
}

func availableShardHosts(candidates []shardHost) []shardHost {
	hosts := slices.DeleteFunc(candidates, func(h shardHost) bool { return h.slots == 0 })
	// A fallback may point back to the primary, but never to an unprobed third host.
	for i, h := range hosts {
		if !slices.ContainsFunc(hosts, func(other shardHost) bool { return other.name == h.builder.Fallback }) {
			hosts[i].builder.Fallback = ""
		}
	}
	return hosts
}

// Start one lane per slot, alternating hosts before filling second slots.
// Faster lanes draw more work. A failed shard never cancels its siblings.
func scheduleShards(ctx context.Context, hosts []shardHost, count int, execute func(int, shardHost) shardResult) []shardResult {
	results := make([]shardResult, count)
	var lanes []shardHost
	for slot := 0; len(lanes) < count; slot++ {
		before := len(lanes)
		for _, h := range hosts {
			if slot < h.slots && len(lanes) < count {
				lanes = append(lanes, h)
			}
		}
		if len(lanes) == before {
			break
		}
	}
	next := make(chan int, count)
	for i := len(lanes); i < count; i++ {
		next <- i
	}
	close(next)
	var wg sync.WaitGroup
	for first, h := range lanes {
		wg.Go(func() {
			i := first
			for ctx.Err() == nil {
				results[i] = execute(i, h)
				var ok bool
				i, ok = <-next
				if !ok {
					return
				}
			}
		})
	}
	wg.Wait()
	for i := range results {
		r := &results[i]
		if r.run.Status != "" {
			continue
		}
		if r.err != nil {
			r.run.Status = "failed"
		} else {
			r.run.Status, r.err = "cancelled", context.Canceled
		}
	}
	return results
}

func shardCommand(resolve resolver, c *config.Config) *cobra.Command {
	var shards, requires []string
	var discover, plan bool
	var platform string
	cmd := &cobra.Command{Use: "shard (--discover | --shard VALUE ...) -- command [args...]", Short: "Run independent test shards across compatible builders", Args: cobra.MinimumNArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if discover && len(shards) > 0 {
			return fmt.Errorf("choose --discover or --shard")
		}
		if !discover && (len(shards) == 0 || !slices.Contains(args[1:], "{}")) {
			return fmt.Errorf("supply --shard VALUE and a standalone {} argument")
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		p, err := workspace.Scan(cmd.Context(), cwd)
		if err != nil {
			return err
		}
		p.Requirements, err = p.Requirements.With(platform, append([]string{args[0]}, requires...))
		if err != nil {
			return err
		}
		hosts, err := shardHosts(cmd, resolve, c, p.Requirements)
		if err != nil {
			return err
		}
		if discover {
			return discoverShards(cmd, c, p, hosts, args, plan)
		}
		var groups []discovery.Group
		for _, value := range shards {
			argv := slices.Clone(args)
			for j, arg := range argv {
				if arg == "{}" {
					argv[j] = value
				}
			}
			groups = append(groups, discovery.Group{Argv: argv})
		}
		return runGroups(cmd, c, p, hosts, groups, plan)
	}}
	cmd.Flags().BoolVar(&discover, "discover", false, "discover independent test groups on the builder")
	cmd.Flags().BoolVar(&plan, "plan", false, "show proposed shards without executing tests")
	cmd.Flags().StringArrayVar(&shards, "shard", nil, "replace {} with this exact argument (repeatable)")
	cmd.Flags().StringArrayVar(&requires, "requires", nil, "additional required PATH tool (repeatable)")
	cmd.Flags().StringVar(&platform, "platform", "", "required OS/architecture, e.g. linux/amd64")
	balanceFlags(cmd)
	return cmd
}

func runGroups(cmd *cobra.Command, c *config.Config, p *workspace.Project, hosts []shardHost, groups []discovery.Group, plan bool) error {
	g := &graphPlan{}
	candidates := map[int][]shardHost{}
	for i, group := range groups {
		g.Tasks = append(g.Tasks, graphTask{ID: group.ID, Argv: group.Argv, Dir: p.Source.Dir, group: i})
		g.order = append(g.order, i)
		candidates[i] = hosts
	}
	if plan {
		return showShardPlan(cmd, p, baseline(g, candidates))
	}
	var mu sync.Mutex
	var batch remote.Batch
	defer batch.Close()
	results := runBatch(cmd, p, c.Policy, g, candidates, func(i int, h shardHost) shardResult {
		child := &cobra.Command{}
		child.SetContext(cmd.Context())
		child.SetOut(remote.LockedWriter(&mu, cmd.OutOrStdout()))
		child.SetErr(remote.LockedWriter(&mu, cmd.ErrOrStderr()))
		var result shardResult
		opts := runOptions{batch: &batch, snapshot: p, result: &result.run, noArtifacts: true}
		result.err = opts.runCommand(child, h.name, h.builder, c.Builders[h.builder.Fallback], g.Tasks[i].Argv)
		return result
	})
	var failure error
	for i, r := range results {
		cmd.PrintErrf("shard %d  %s  %s", i+1, r.run.Status, r.run.Builder)
		if groups[i].ID != "" {
			cmd.PrintErrf("  %s", groups[i].ID)
		}
		if r.run.ID != 0 {
			cmd.PrintErrf(" #%d", r.run.ID)
		}
		if r.err != nil {
			cmd.PrintErrf("  %v", r.err)
			if failure == nil {
				failure = r.err
			}
		}
		cmd.PrintErrln()
	}
	return failure
}

func showShardPlan(cmd *cobra.Command, p *workspace.Project, s schedule) error {
	enabled, _ := cmd.Flags().GetBool("balance")
	d, cost := s.plan(cmd.Context(), p, enabled)
	cmd.Printf("schedule: %s\n", d.reason)
	for _, i := range d.order {
		task := s.graph.Tasks[i]
		cmd.Printf("shard %d", i+1)
		if task.ID != "" {
			cmd.Printf(" %s", task.ID)
		}
		for _, h := range s.hosts[task.group] {
			if d.only != "" && d.only != h.name {
				continue
			}
			cmd.Printf(" %s", h.name)
			if cost != nil && cost[i][h.name].Samples > 0 {
				cmd.Printf("~%s", duration(cost[i][h.name].Total))
			}
		}
		cmd.Println()
	}
	return cmd.Context().Err()
}
