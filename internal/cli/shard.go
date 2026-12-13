package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type shardHost struct {
	name    string
	builder config.Builder
	slots   int
}

type shardResult struct {
	run build.Run
	err error
}

type sharedStream struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s sharedStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// Resolve only the selected builder and its direct fallback. Explicit pins
// already clear Fallback. Check the workload's executable before admitting work.
func shardHosts(cmd *cobra.Command, resolve resolver, c *config.Config, platform string, tools []string) ([]shardHost, error) {
	name, b, err := resolve()
	if err != nil {
		return nil, err
	}
	var checks []string
	for _, tool := range tools {
		if !regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]*$`).MatchString(tool) {
			return nil, fmt.Errorf("expected a PATH executable, got %q", tool)
		}
		checks = append(checks, "command -v "+tool+" >/dev/null")
	}
	names := []string{name}
	if b.Fallback != "" {
		names = append(names, b.Fallback)
	}
	candidates := make([]shardHost, len(names))
	var wg sync.WaitGroup
	var mu sync.Mutex
	diag := sharedStream{&mu, cmd.ErrOrStderr()}
	for i, n := range names {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
			defer cancel()
			builder := c.Builders[n]
			builder.Fallback = ""
			client := remote.SSH{Host: builder.Host, Stderr: diag}
			d, err := client.Deploy(ctx)
			if err == nil && platform != "" && d.Platform != platform {
				err = fmt.Errorf("platform %s, need %s", d.Platform, platform)
			}
			if err == nil {
				if e := client.Command(ctx, strings.Join(checks, " && ")).Run(); e != nil {
					err = fmt.Errorf("check executables %v: %w", tools, e)
				}
			}
			if err != nil {
				_, _ = fmt.Fprintf(diag, "nova: skipping %s: %v\n", n, err)
				return
			}
			slots := builder.JobLimit()
			if slots == 0 {
				slots = d.Capacity.Jobs()
			}
			candidates[i] = shardHost{n, builder, slots}
		})
	}
	wg.Wait()
	hosts := slices.DeleteFunc(candidates, func(h shardHost) bool { return h.slots == 0 })
	if len(hosts) == 0 {
		return nil, fmt.Errorf("no compatible builder for %v", tools)
	}
	if len(hosts) == 2 {
		for i, h := range hosts {
			hosts[i].builder.Fallback = c.Builders[h.name].Fallback
		}
	}
	return hosts, nil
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
		if results[i].run.Status == "" {
			results[i].run.Status = "cancelled"
			results[i].err = context.Canceled
		}
	}
	return results
}

func shardCommand(resolve resolver, c *config.Config) *cobra.Command {
	var shards, requires []string
	var platform string
	cmd := &cobra.Command{Use: "shard --shard VALUE ... -- command ... {} ...", Short: "Run independent test shards across compatible builders", Args: cobra.MinimumNArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if len(shards) == 0 || !slices.Contains(args[1:], "{}") {
			return fmt.Errorf("supply --shard VALUE and a standalone {} argument")
		}
		hosts, err := shardHosts(cmd, resolve, c, platform, append([]string{args[0]}, requires...))
		if err != nil {
			return err
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		p, err := workspace.Scan(cmd.Context(), cwd)
		if err != nil {
			return err
		}
		var mu sync.Mutex
		results := scheduleShards(cmd.Context(), hosts, len(shards), func(i int, h shardHost) shardResult {
			child := &cobra.Command{}
			child.SetContext(cmd.Context())
			child.SetOut(sharedStream{&mu, cmd.OutOrStdout()})
			child.SetErr(sharedStream{&mu, cmd.ErrOrStderr()})
			argv := slices.Clone(args)
			for j, arg := range argv {
				if arg == "{}" {
					argv[j] = shards[i]
				}
			}
			var result shardResult
			opts := runOptions{snapshot: p, result: &result.run, noArtifacts: true}
			result.err = opts.runCommand(child, h.name, h.builder, c.Builders[h.builder.Fallback], argv)
			return result
		})
		var failure error
		for i, r := range results {
			cmd.PrintErrf("shard %d %q  %s  %s", i+1, shards[i], r.run.Status, r.run.Builder)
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
	}}
	cmd.Flags().StringArrayVar(&shards, "shard", nil, "replace {} with this exact argument (repeatable)")
	cmd.Flags().StringArrayVar(&requires, "requires", nil, "additional required PATH tool (repeatable)")
	cmd.Flags().StringVar(&platform, "platform", "", "required OS/architecture, e.g. linux/amd64")
	return cmd
}
