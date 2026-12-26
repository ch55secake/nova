package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type estimates []map[string]history.Estimate

type schedule struct {
	graph  *graphPlan
	hosts  map[int][]shardHost
	order  []int
	prefer estimates
	only   string
}

func baseline(g *graphPlan, hosts map[int][]shardHost) schedule {
	return schedule{graph: g, hosts: hosts, order: g.order}
}

func (s schedule) choose(i int, active map[string]int, pin string) shardHost {
	var best shardHost
	for _, h := range s.hosts[s.graph.Tasks[i].group] {
		if pin != "" && pin != h.name || s.only != "" && s.only != h.name || active[h.name] >= h.slots {
			continue
		}
		if best.name == "" || s.less(i, h.name, best.name, active) {
			best = h
		}
	}
	return best
}

func (s schedule) less(i int, a, b string, active map[string]int) bool {
	if a == extraLane || b == extraLane {
		return b == extraLane
	}
	if s.prefer != nil {
		left, right := s.prefer[i][a].Total, s.prefer[i][b].Total
		if left != right {
			return left < right
		}
	}
	return active[a] < active[b]
}

func (s schedule) run(ctx context.Context, execute func(int, shardHost) shardResult) []shardResult {
	done := make(chan completion)
	return s.dispatch(ctx, func(i int, h shardHost) {
		if s.only != "" {
			h.builder.Fallback = ""
		}
		go func() { done <- completion{i, h.name, execute(i, h)} }()
	}, func() completion { return <-done })
}

func (s schedule) costs(t history.Timings) estimates {
	cost := make(estimates, len(s.order))
	for i, task := range s.graph.Tasks {
		cost[i] = map[string]history.Estimate{}
		for _, h := range s.hosts[task.group] {
			if e := t.Estimate(task.Dir, task.Argv, h.name, h.platform); e.Samples > 0 {
				cost[i][h.name] = e
			}
		}
	}
	return cost
}

// Bottom-up rank is the longest remaining dependency chain, not the sum
// of sibling durations. Positive costs keep this stable order topological.
func (s schedule) ranked(cost estimates) (schedule, bool) {
	rank := make([]time.Duration, len(s.order))
	complete := true
	for _, i := range slices.Backward(s.order) {
		t := s.graph.Tasks[i]
		if len(cost[i]) == 0 {
			return s, false
		}
		complete = complete && len(cost[i]) == len(s.hosts[t.group])
		var fastest time.Duration
		for _, e := range cost[i] {
			if fastest == 0 || e.Total < fastest {
				fastest = e.Total
			}
		}
		rank[i] += fastest
		for _, j := range t.deps {
			rank[j] = max(rank[j], rank[i])
		}
	}
	s.order = slices.Clone(s.order)
	slices.SortStableFunc(s.order, func(a, b int) int { return cmp.Compare(rank[b], rank[a]) })
	return s, complete
}

type projection struct {
	wall, execution time.Duration
	finish          []time.Duration
	start           []time.Duration
	assigned        []string
}

// Virtual time advances to the next completion. Dispatch ties are resolved
// in launch order, so replay is deterministic even with identical samples.
func (s schedule) replay(ctx context.Context, cost estimates) projection {
	var pending []completion
	p := projection{
		finish:   make([]time.Duration, len(s.order)),
		start:    make([]time.Duration, len(s.order)),
		assigned: make([]string, len(s.order)),
	}
	s.dispatch(ctx, func(i int, h shardHost) {
		e := cost[i][h.name]
		p.start[i], p.assigned[i] = p.wall, h.name
		p.finish[i] = p.wall + e.Total
		p.execution += e.Execution
		var r shardResult
		r.run.Status = "succeeded"
		pending = append(pending, completion{i, h.name, r})
	}, func() completion {
		next := 0
		for k, c := range pending {
			if p.finish[c.i] < p.finish[pending[next].i] {
				next = k
			}
		}
		c := pending[next]
		pending = slices.Delete(pending, next, next+1)
		p.wall = p.finish[c.i]
		return c
	})
	return p
}

type decision struct {
	schedule
	reason    string
	original  time.Duration
	predicted projection
}

func (s schedule) balance(ctx context.Context, cost estimates) decision {
	ranked, complete := s.ranked(cost)
	if !complete {
		reason := "input order; insufficient recent history"
		if !slices.Equal(s.order, ranked.order) {
			reason = "longest remaining path first; incomplete builder history, keeping all lanes"
		}
		return decision{schedule: ranked, reason: reason}
	}
	base := s.replay(ctx, cost)
	best := decision{s, "input order; no predicted gain", base.wall, base}
	consider := func(candidate schedule, reason string) {
		p := candidate.replay(ctx, cost)
		if p.wall < best.predicted.wall || p.wall == best.predicted.wall && p.execution < best.predicted.execution {
			best = decision{candidate, reason, base.wall, p}
		}
	}
	consider(ranked, "longest remaining path first")
	ranked.prefer = cost
	consider(ranked, "longest remaining path first, fastest available builder")
	// A single builder is legal only if it can run every placement group.
	for _, h := range s.hosts[s.graph.Tasks[0].group] {
		if slices.ContainsFunc(cost, func(byHost map[string]history.Estimate) bool { return byHost[h.name].Samples == 0 }) {
			continue
		}
		ranked.only = h.name
		consider(ranked, "only "+h.name+"; other lanes cost more than they save")
	}
	return best
}

func balanceFlags(cmd *cobra.Command) {
	cmd.Flags().Duration("capacity-start", 0, "model a hypothetical VM startup time with --timings (observe only)")
	cmd.Flags().Bool("balance", true, "use recent successful timings to balance work")
	cmd.Flags().Bool("timings", false, "explain scheduling and compare estimated and actual times on stderr")
}

func (s schedule) plan(ctx context.Context, p *workspace.Project, enabled bool) (decision, estimates) {
	if !enabled {
		return decision{schedule: s, reason: "input order; balancing disabled"}, nil
	}
	// Bound replay work even if a caller repeats the same shard thousands of times.
	if len(s.order) > 1024 {
		return decision{schedule: s, reason: "input order; replay limit exceeded"}, nil
	}
	fallback := decision{schedule: s, reason: "input order; history unavailable"}
	store, err := history.Open()
	if err != nil {
		return fallback, nil
	}
	timings, err := store.RecentTimings(ctx, p.Root, p.RepositoryID, time.Now())
	_ = store.Close()
	if err != nil {
		return fallback, nil
	}
	cost := s.costs(timings)
	return s.balance(ctx, cost), cost
}

func runBatch(cmd *cobra.Command, p *workspace.Project, policy config.Policy, g *graphPlan, hosts map[int][]shardHost, execute func(int, shardHost) shardResult) []shardResult {
	ctx := cmd.Context()
	enabled, _ := cmd.Flags().GetBool("balance")
	s := baseline(g, hosts)
	d, cost := s.plan(ctx, p, enabled)
	show, _ := cmd.Flags().GetBool("timings")
	if show && policy.Autoscaling.Enabled {
		d.observeCapacity(cmd, p, policy, cost)
	}
	start := time.Now()
	var results []shardResult
	if cmd.Name() == "shard" && d.only == "" && d.prefer == nil && slices.Equal(s.order, d.order) {
		results = scheduleShards(ctx, hosts[0], len(g.Tasks), execute)
	} else {
		results = d.run(ctx, execute)
	}
	if show {
		d.report(cmd.ErrOrStderr(), cost, results, time.Since(start))
	}
	return results
}

func (d decision) report(out io.Writer, cost estimates, results []shardResult, actual time.Duration) {
	_, _ = fmt.Fprintf(out, "schedule: %s", d.reason)
	if d.predicted.wall > 0 {
		_, _ = fmt.Fprintf(out, "; baseline %s, estimated %s", duration(d.original), duration(d.predicted.wall))
	}
	_, _ = fmt.Fprintf(out, "; actual %s\n", duration(actual))
	for _, i := range d.order {
		r := results[i].run
		if r.Builder == "" {
			continue
		}
		_, _ = fmt.Fprintf(out, "  item %d %s", i+1, r.Builder)
		if cost != nil && cost[i][r.Builder].Samples > 0 {
			e := cost[i][r.Builder]
			if e.Linked {
				_, _ = fmt.Fprint(out, " linked-worktree")
			}
			_, _ = fmt.Fprintf(out, " estimated %s (execution %s, n=%d)", duration(e.Total), duration(e.Execution), e.Samples)
		} else {
			_, _ = fmt.Fprint(out, " estimate unknown")
		}
		_, _ = fmt.Fprintf(out, " actual %s (queue %s, sync %s, execution %s, retrieval %s)\n", duration(r.Total), duration(r.Queue), duration(r.Sync), duration(r.Execution), duration(r.Retrieval))
	}
}
