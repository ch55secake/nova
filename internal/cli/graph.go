package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func graphCommand(name string, resolve resolver, c *config.Config) *cobra.Command {
	var path string
	var explain, profile bool
	var strategy string
	filename := "nova." + name + ".toml"
	cmd := &cobra.Command{Use: name, Short: "Run a declared dependency graph", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) (resultErr error) {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		p, err := workspace.Scan(cmd.Context(), cwd)
		if err != nil {
			return err
		}
		in := cmd.InOrStdin()
		if path != "-" {
			if path == "" {
				path = filepath.Join(p.Root, filename)
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			in = f
		}
		g, err := readGraph(in, p)
		if err != nil {
			return err
		}
		if explain {
			if len(g.Serial) > 0 {
				cmd.Printf("serial: %s\n", commandLine(g.Serial))
			}
			g.explain(cmd.OutOrStdout())
			return nil
		}
		if name == "check" {
			pick, err := planCheck(cmd, p, g, resolve, c, strategy, profile)
			if err != nil {
				return err
			}
			defer func() { pick.finish(cmd, resultErr) }()
			if pick.serial {
				name, b, err := resolve()
				if err != nil {
					return err
				}
				opts := runOptions{profile: profile, noArtifacts: true}
				return opts.runCommand(cmd, name, b, c.Builders[b.Fallback], g.Serial)
			}
		}
		stage, err := os.MkdirTemp(p.Root, ".nova-artifacts-graph-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(stage) }()
		if err := freezeGraph(cmd.Context(), p, stage); err != nil {
			return fmt.Errorf("snapshot graph: %w", err)
		}
		if len(g.Tasks) > 1 || g.Tasks[0].Cache != "" {
			p.Source.Graph = graphSnapshot(p.Source)
		}
		hosts := make(map[int][]shardHost)
		cache := make(map[string][]shardHost)
		for _, t := range g.Tasks {
			req := t.Requirements
			key := req.Platform + ":" + strings.Join(req.Tools, ",")
			if cache[key] == nil {
				cache[key], err = shardHosts(cmd, resolve, c, req)
				if err != nil {
					return fmt.Errorf("task %s: %w", t.ID, err)
				}
			}
			hosts[t.group] = cache[key]
		}
		var mu sync.Mutex
		stages := map[string]config.Builder{}
		defer func() {
			for name, b := range stages {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				client := remote.SSH{Multiplex: true, Host: b.Host, Routes: b.Routes, SSHConfig: b.SSHConfig, Stderr: cmd.ErrOrStderr()}
				if err := client.ClearGraph(ctx, *p.Source.Graph); err != nil {
					cmd.PrintErrf("nova: clean intermediate files on %s: %v\n", name, err)
				}
				cancel()
			}
		}()
		var batch remote.Batch
		defer batch.Close()
		results := runBatch(cmd, p, c.Policy, g, hosts, func(i int, h shardHost) shardResult {
			task := g.Tasks[i]
			if len(task.Intermediates) > 0 {
				mu.Lock()
				stages[h.name] = h.builder
				mu.Unlock()
			}
			project := g.project(p, task)
			child := &cobra.Command{}
			child.SetContext(cmd.Context())
			child.SetOut(remote.LockedWriter(&mu, cmd.OutOrStdout()))
			child.SetErr(remote.LockedWriter(&mu, cmd.ErrOrStderr()))
			var result shardResult
			opts := runOptions{batch: &batch, profile: profile, snapshot: project, result: &result.run, artifacts: task.Outputs, noArtifacts: len(task.Outputs) == 0}
			h.builder.Fallback = ""
			result.err = opts.runCommand(child, h.name, h.builder, config.Builder{}, task.Argv)
			return result
		})
		var failure error
		for i, r := range results {
			cmd.PrintErrf("task %s  %s", g.Tasks[i].ID, r.run.Status)
			if r.run.ID != 0 {
				cmd.PrintErrf("  %s #%d", r.run.Builder, r.run.ID)
			}
			if r.err != nil {
				cmd.PrintErrf("  %v", r.err)
				if failure == nil {
					failure = r.err
				}
			}
			cmd.PrintErrln()
		}
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		if failure != nil {
			return failure
		}
		return remote.PublishGraph(cmd.Context(), p.Root, stage, g.outputs)
	}}
	if name == "check" {
		cmd.Short = "Choose a serial or parallel project check"
		cmd.Flags().StringVar(&strategy, "strategy", "auto", "auto, serial or parallel")
	}
	cmd.Flags().BoolVar(&profile, "profile", false, "record tool spans for each command")
	cmd.Flags().StringVar(&path, "plan", "", "TOML file (default project "+filename+", - for stdin)")
	cmd.Flags().BoolVar(&explain, "explain", false, "validate and print task order and placement constraints offline")
	balanceFlags(cmd)
	return cmd
}

type completion struct {
	i      int
	host   string
	result shardResult
}

// Both replay and live execution release capacity one completion at a time.
// No lane receives a fixed queue or retries a started command.
func (s schedule) dispatch(ctx context.Context, start func(int, shardHost), wait func() completion) []shardResult {
	g := s.graph
	results := make([]shardResult, len(g.Tasks))
	active := map[string]int{}
	pinned := map[int]string{}
	running := 0
	for {
		for _, i := range s.order {
			t := g.Tasks[i]
			if results[i].run.Status != "" {
				continue
			}
			if ctx.Err() != nil {
				results[i].run.Status = "cancelled"
				results[i].err = ctx.Err()
				continue
			}
			ready := true
			for _, j := range t.deps {
				switch results[j].run.Status {
				case "succeeded":
				case "", "running":
					ready = false
				default:
					results[i].run.Status = "blocked"
					ready = false
				}
			}
			if !ready {
				continue
			}
			chosen := s.choose(i, active, pinned[t.group])
			if chosen.name == "" {
				continue
			}
			pinned[t.group] = chosen.name
			active[chosen.name]++
			results[i].run.Status = "running"
			running++
			start(i, chosen)
		}
		if running == 0 {
			return results
		}
		c := wait()
		running--
		active[c.host]--
		if c.result.run.Status == "" {
			c.result.run.Status = "failed"
		}
		results[c.i] = c.result
	}
}

// Keep a single immutable copy of working bytes. The original checkout
// supplies Git objects by captured hash, never later working-tree contents.
func freezeGraph(ctx context.Context, p *workspace.Project, stage string) error {
	root, err := os.OpenRoot(p.Root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range p.Source.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		dest := filepath.Join(stage, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := root.Readlink(name)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, dest); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected file type at %q", name)
		}
		if err := copySource(root, name, dest, info.Mode().Perm()); err != nil {
			return err
		}
		// A fresh timestamp makes incremental runners rebuild unchanged inputs.
		if err := os.Chtimes(dest, info.ModTime(), info.ModTime()); err != nil {
			return err
		}
	}
	p.Source.Snapshot = stage
	return nil
}

func copySource(root *os.Root, name, dest string, mode os.FileMode) error {
	src, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	closeErr := dst.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func graphSnapshot(m workspace.Manifest) *workspace.GraphSnapshot {
	return &workspace.GraphSnapshot{
		Base:  fmt.Sprintf("%x", sha256.Sum256([]byte("graph:"+m.ID))),
		Token: rand.Text(), Count: len(m.Files),
	}
}

func privateProject(p *workspace.Project) *workspace.Project {
	task := *p
	task.Source.Disposable = true
	var id [32]byte
	_, _ = rand.Read(id[:])
	task.Source.ID = fmt.Sprintf("%x", id)
	task.Source.Files = slices.Clip(p.Source.Files)
	return &task
}

func (g *graphPlan) project(p *workspace.Project, t graphTask) *workspace.Project {
	task := privateProject(p)
	task.Requirements = t.Requirements
	task.Source.Dir = t.Dir
	if t.Cache == "cargo" {
		if scope := p.CargoSeedScope(); scope != "" {
			task.Source.CargoSeed = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("graph:%s:%q:%q", scope, t.ID, t.Argv))))
		}
	}
	if p.Source.Graph != nil {
		graph := *p.Source.Graph
		graph.Give = t.Intermediates
		for _, j := range t.deps {
			graph.Take = append(graph.Take, g.Tasks[j].Intermediates...)
		}
		task.Source.Graph = &graph
	}
	for _, j := range t.deps {
		task.Source.Files = append(task.Source.Files, g.Tasks[j].Outputs...)
	}
	return task
}
