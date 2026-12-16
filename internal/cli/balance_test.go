package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/history"
)

func replayBatch(a, b []int) (schedule, estimates) {
	g := &graphPlan{}
	hosts := map[int][]shardHost{}
	cost := make(estimates, len(a))
	for i := range a {
		g.order = append(g.order, i)
		g.Tasks = append(g.Tasks, graphTask{group: i, Argv: []string{"test", "sensitive"}})
		hosts[i] = []shardHost{{name: "a", slots: 1}, {name: "b", slots: 1}}
		cost[i] = map[string]history.Estimate{}
		for host, seconds := range map[string]int{"a": a[i], "b": b[i]} {
			d := time.Duration(seconds) * time.Second
			cost[i][host] = history.Estimate{Total: d, Execution: d, Samples: 5}
		}
	}
	return baseline(g, hosts), cost
}

func TestBalanceReplay(t *testing.T) {
	for _, tc := range []struct {
		name          string
		a, b          []int
		before, after int
	}{
		{"skewed", []int{2, 2, 2, 2, 10}, []int{2, 2, 2, 2, 10}, 14, 10},
		{"heterogeneous", []int{12, 2, 2, 2}, []int{4, 4, 4, 4}, 12, 8},
		{"overhead", []int{2, 2, 2}, []int{12, 12, 12}, 12, 6},
		{"uniform", []int{3, 3, 3, 3}, []int{3, 3, 3, 3}, 6, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, cost := replayBatch(tc.a, tc.b)
			if tc.name == "overhead" {
				for _, row := range cost {
					row["b"] = history.Estimate{Total: 12 * time.Second, Execution: time.Second, Samples: 5}
				}
			}
			before := s.replay(t.Context(), cost)
			d := s.balance(t.Context(), cost)
			after := d.predicted
			if before.wall != time.Duration(tc.before)*time.Second || after.wall != time.Duration(tc.after)*time.Second {
				t.Fatalf("wall %s -> %s: %s", before.wall, after.wall, d.reason)
			}
			if tc.name == "overhead" && d.only != "a" {
				t.Fatalf("expected one builder, got %s", d.reason)
			}
			for _, p := range []projection{before, after} {
				slices.Sort(p.finish)
				t.Logf("wall=%s tail (last minus penultimate)=%s execution=%s", p.wall, p.wall-p.finish[len(p.finish)-2], p.execution)
			}
		})
	}
}

func TestBalanceDependencyAndSparseHistory(t *testing.T) {
	s, cost := replayBatch([]int{5, 5, 1, 9}, []int{5, 5, 1, 9})
	s.graph.Tasks[3].deps = []int{2}
	d := s.balance(t.Context(), cost)
	if d.order[0] != 2 || d.original != 15*time.Second || d.predicted.wall != 10*time.Second {
		t.Fatalf("did not unblock chain: %+v", d)
	}
	delete(cost[2], "b")
	partial := s.balance(t.Context(), cost)
	if partial.order[0] != 2 || partial.only != "" || partial.predicted.wall != 0 {
		t.Fatalf("assumed unknown host cost: %+v", partial)
	}
	delete(cost[2], "a")
	sparse := s.balance(t.Context(), cost)
	if !slices.Equal(sparse.order, []int{0, 1, 2, 3}) || sparse.predicted.wall != 0 {
		t.Fatalf("did not retain baseline: %+v", sparse)
	}
}

func TestBalanceDrift(t *testing.T) {
	// Replay against different measurements: the slow shard moved from
	// fifth to fourth, so the historical priority can now hurt latency.
	s, learned := replayBatch([]int{2, 2, 2, 2, 10}, []int{2, 2, 2, 2, 10})
	_, observed := replayBatch([]int{2, 2, 2, 10, 2}, []int{2, 2, 2, 10, 2})
	d := s.balance(t.Context(), learned)
	before, after := s.replay(t.Context(), observed), d.replay(t.Context(), observed)
	if before.wall != 12*time.Second || after.wall != 14*time.Second || after.execution != before.execution {
		t.Fatalf("unexpected drift replay: %+v -> %+v", before, after)
	}
}

func TestBalanceReport(t *testing.T) {
	s, cost := replayBatch([]int{2, 2, 2}, []int{12, 12, 12})
	d := s.balance(t.Context(), cost)
	results := d.run(t.Context(), func(i int, h shardHost) shardResult {
		var r shardResult
		r.run.Status = "succeeded"
		r.run.Builder = h.name
		r.run.Argv = s.graph.Tasks[i].Argv
		r.run.Total = 3 * time.Second
		return r
	})
	var out bytes.Buffer
	d.report(&out, cost, results, 9*time.Second)
	if strings.Contains(out.String(), "sensitive") || !strings.Contains(out.String(), "baseline 12s, estimated 6s; actual 9s") || !strings.Contains(out.String(), "only a") {
		t.Fatal(out.String())
	}
}
