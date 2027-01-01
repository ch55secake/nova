package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

// This lane exists only in a private replay. It has no builder or lease.
const extraLane = "\x00overflow"

type capacityModel struct {
	decision
	cost     estimates
	waiting  []int
	ready    []time.Duration
	slots    map[string]int
	runnable int
}

func (d decision) capacity(cost estimates, platform string) capacityModel {
	m := capacityModel{decision: d, cost: slices.Clone(cost), ready: make([]time.Duration, len(cost))}
	m.hosts = make(map[int][]shardHost)
	m.only = ""
	m.slots = map[string]int{}
	for group, hosts := range d.hosts {
		var lanes []shardHost
		for _, h := range hosts {
			if d.only != "" && h.name != d.only {
				continue
			}
			lanes = append(lanes, h)
			m.slots[h.name] = h.slots
		}
		m.hosts[group] = lanes
	}
	m.addCandidates(platform)
	return m
}

func (m *capacityModel) addCandidates(platform string) {
	groupSize := make(map[int]int)
	for _, t := range m.graph.Tasks {
		groupSize[t.group]++
	}
	for i, t := range m.graph.Tasks {
		for _, dep := range t.deps {
			m.ready[i] = max(m.ready[i], m.predicted.finish[dep])
		}
		if len(t.deps) == 0 {
			m.runnable++
		}
		// Never move an artifact producer/consumer or a co-located group.
		if groupSize[t.group] != 1 || len(t.Outputs) != 0 || slices.ContainsFunc(t.deps, func(j int) bool {
			return len(m.graph.Tasks[j].Outputs) != 0
		}) {
			continue
		}
		for _, h := range m.hosts[i] {
			if h.platform != platform || t.Requirements.Platform != "" && t.Requirements.Platform != platform {
				continue
			}
			e := m.cost[i][h.name]
			e.Total += e.Cold
			m.cost[i] = maps.Clone(m.cost[i])
			m.cost[i][extraLane] = e
			m.hosts[i] = append(m.hosts[i], shardHost{name: extraLane, slots: 1})
			if m.predicted.start[i] > m.ready[i] {
				m.waiting = append(m.waiting, i)
			}
			break
		}
	}
}

// Other sessions are a point-in-time observation. Don't guess when their
// slots will open or turn local history into a remote reservation.
func (m capacityModel) availability(live []history.Observation) (free, total int) {
	left := maps.Clone(m.slots)
	for _, n := range left {
		total += n
	}
	free = total
	for _, r := range live {
		switch r.Status {
		case build.Syncing, build.Running, build.Retrieving:
			if left[r.Builder] > 0 {
				left[r.Builder]--
				free--
			}
		}
	}
	return free, total
}

// Apply ordinary queue thresholds to simulated runnable wait intervals.
// Blocked dependency time is never counted as demand.
func (m capacityModel) threshold(a config.Autoscaling, boot time.Duration) time.Duration {
	pressure, limit, _ := a.Durations()
	first := m.predicted.wall
	for _, i := range m.waiting {
		if at := m.ready[i] + limit; at < m.predicted.start[i] {
			first = min(first, at)
		}
		at := m.ready[i] + pressure
		if at >= first {
			continue
		}
		n, long := 0, false
		for _, j := range m.waiting {
			if m.ready[j] <= m.ready[i] && at < m.predicted.start[j] {
				n++
				long = long || m.cost[j][extraLane].Execution >= boot
			}
		}
		if n >= a.MinQueued && long {
			first = at
		}
	}
	return first
}

type capacityResult struct {
	wall, idle, cold, transfer time.Duration
	items                      int
}

func (m capacityModel) simulate(ctx context.Context, arrival time.Duration) capacityResult {
	r := capacityResult{wall: m.predicted.wall}
	if arrival >= r.wall || len(m.waiting) == 0 {
		return r
	}
	// Reserve the virtual slot with a synthetic first task. Its completion
	// wakes the same dispatcher as a real completion, even mid-wave.
	s := m.schedule
	g := *s.graph
	boot := len(g.Tasks)
	g.Tasks = append(slices.Clone(g.Tasks), graphTask{group: boot})
	s.graph = &g
	s.order = append([]int{boot}, s.order...)
	s.hosts = maps.Clone(s.hosts)
	s.hosts[boot] = []shardHost{{name: extraLane, slots: 1}}
	cost := append(slices.Clone(m.cost), map[string]history.Estimate{extraLane: {Total: arrival}})
	p := s.replay(ctx, cost)
	r.wall, r.idle = p.wall, p.wall-arrival
	for i, host := range p.assigned[:boot] {
		if host == extraLane {
			e := cost[i][host]
			r.items++
			r.idle -= e.Total
			r.cold += e.Cold
			r.transfer += e.Transfer
		}
	}
	return r
}

func (d decision) observeCapacity(cmd *cobra.Command, p *workspace.Project, policy config.Policy, cost estimates) {
	a := policy.Autoscaling
	if cmd.Flags().Changed("builder") || overflowReason(a, p, p.Requirements, nil) != "" {
		return
	}
	diag := displayFor(cmd.ErrOrStderr())
	if d.predicted.wall == 0 {
		diag.message("capacity preview: incomplete estimate; keeping the queue pressure policy")
		return
	}
	store, err := history.Open()
	if err != nil {
		return
	}
	ctx := cmd.Context()
	boot, starts, err := store.Capacity(ctx, a.Provider, time.Now())
	_ = store.Close()
	if err != nil || ctx.Err() != nil {
		return
	}
	diag.message("capacity preview only: %d/%d starts today, no predictive starts", starts, a.Daily)
	source := "measured"
	if cmd.Flags().Changed("capacity-start") {
		boot, _ = cmd.Flags().GetDuration("capacity-start")
		source = "assumed"
	}
	switch {
	case starts >= a.Daily:
		diag.field("Capacity", "daily budget exhausted")
	case boot <= 0:
		diag.field("Capacity", "insufficient startup history; keeping the queue pressure policy")
	default:
		d.capacity(cost, a.Platform).reportCapacity(cmd, a, source, boot)
	}
}

func (m capacityModel) reportCapacity(cmd *cobra.Command, a config.Autoscaling, source string, boot time.Duration) {
	ctx := cmd.Context()
	now := m.simulate(ctx, boot)
	at := m.threshold(a, boot)
	diag := displayFor(cmd.ErrOrStderr())
	diag.field("Work", fmt.Sprintf("%d ready, %d blocked, %d eligible waits", m.runnable, len(m.cost)-m.runnable, len(m.waiting)))
	diag.field("VM startup", duration(boot)+" ("+source+")")
	if live, err := history.Observations(history.Filter{Limit: 1024}, true); err == nil {
		free, total := m.availability(live)
		diag.field("Availability", fmt.Sprintf("%d/%d slots appear free", free, total))
	}
	diag.field("Estimated time", fmt.Sprintf("%s on permanent builders, %s with an extra slot; potential saving %s",
		duration(m.predicted.wall), duration(now.wall), duration(max(0, m.predicted.wall-now.wall))))
	diag.field("Extra slot", fmt.Sprintf("%s, cold %s, transfer %s, idle %s",
		count(int64(now.items), "item"), duration(now.cold), duration(now.transfer), duration(now.idle)))
	pressure := "threshold not reached"
	if at < m.predicted.wall && boot < m.predicted.wall-at {
		pressure = fmt.Sprintf("threshold at %s, estimated finish at %s", duration(at), duration(m.simulate(ctx, at+boot).wall))
	} else if at < m.predicted.wall {
		pressure = "threshold at " + duration(at) + "; extra slot arrives too late"
	}
	diag.field("Queue pressure", pressure)
}
