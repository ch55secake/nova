package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func TestCapacityReplay(t *testing.T) {
	ctx := t.Context()
	work := []int{10, 10, 10, 10, 10, 10}
	s, cost := replayBatch(work, work)
	a := config.Autoscaling{MinQueued: 2, Pressure: "5s", MaxWait: "15s"}
	d := s.balance(ctx, cost)
	m := d.capacity(cost, "")
	boot := 2 * time.Second
	at := m.threshold(a, boot)
	now, later := m.simulate(ctx, boot), m.simulate(ctx, at+boot)
	if len(m.waiting) != 4 || d.predicted.wall != 30*time.Second ||
		now.wall != 22*time.Second || now.items != 2 || at != 5*time.Second || later.wall != 27*time.Second {
		t.Fatalf("waiting=%v permanent=%s now=%+v pressure=%s later=%+v", m.waiting, d.predicted.wall, now, at, later)
	}
	burst := []history.Observation{
		{Run: build.Run{Builder: "a", Status: build.Syncing}},
		{Run: build.Run{Builder: "b", Status: build.Queued}},
		{Run: build.Run{Builder: "other", Status: build.Running}},
	}
	if free, total := m.availability(burst); free != 1 || total != 2 {
		t.Fatal(free, total)
	}
	if slow := m.simulate(ctx, time.Minute); slow.items != 0 || slow.wall != d.predicted.wall {
		t.Fatal(slow)
	}
	if r := m.simulate(ctx, 21*time.Second); r.idle != 9*time.Second || r.items != 0 {
		t.Fatal(r)
	}
	if got := d.capacity(cost, "other").simulate(ctx, boot); got.items != 0 {
		t.Fatal(got)
	}
	for i := range cost {
		if len(cost[i]) != 2 || len(s.hosts[i]) != 2 {
			t.Fatal("replay changed live candidates")
		}
		s.graph.Tasks[i].group = 0
	}
	if got := s.balance(ctx, cost).capacity(cost, ""); len(got.waiting) != 0 {
		t.Fatal("split a placement group")
	}
}

func TestCapacityDependencyWaves(t *testing.T) {
	ctx := t.Context()
	work := []int{10, 10, 10, 10, 10}
	s, cost := replayBatch(work, work)
	for i := 1; i < len(work); i++ {
		s.graph.Tasks[i].deps = []int{i - 1}
	}
	m := s.balance(ctx, cost).capacity(cost, "")
	if m.runnable != 1 || len(m.waiting) != 0 || m.simulate(ctx, time.Second).wall != 50*time.Second {
		t.Fatal("serial dependencies counted as pressure")
	}
	for i := 1; i < len(work); i++ {
		s.graph.Tasks[i].deps = []int{0}
		e := cost[i]["a"]
		e.Cold, e.Transfer = 3*time.Second, time.Second
		cost[i]["a"] = e
	}
	m = s.balance(ctx, cost).capacity(cost, "")
	a := config.Autoscaling{MinQueued: 2, Pressure: "5s", MaxWait: "8s"}
	if at := m.threshold(a, time.Second); at != 15*time.Second {
		t.Fatal(at)
	}
	if at := m.threshold(a, 12*time.Second); at != 18*time.Second {
		t.Fatal("short jobs should defer until max wait", at)
	}
	if got := m.simulate(ctx, time.Second); got.cold != 3*time.Second || got.transfer != time.Second || got.idle != 16*time.Second {
		t.Fatal(got)
	}
	s.graph.Tasks[0].Outputs = []string{"generated"}
	if got := s.balance(ctx, cost).capacity(cost, ""); len(got.waiting) != 0 {
		t.Fatal("moved artifact consumers")
	}
}

func TestCapacityObservation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	balanceFlags(cmd)
	cmd.Flags().String("builder", "", "")
	var buf bytes.Buffer
	cmd.SetErr(&buf)
	p := &workspace.Project{}
	policy := config.Policy{Autoscaling: config.Autoscaling{Enabled: true, Daily: 1, MinQueued: 2, Pressure: "1s", MaxWait: "5s"}}
	work := []int{10, 10, 10}
	s, cost := replayBatch(work, work)
	d := s.balance(t.Context(), cost)
	observe := func(want string) {
		t.Helper()
		buf.Reset()
		d.observeCapacity(cmd, p, policy, cost)
		if (want == "" && buf.Len() != 0) || !strings.Contains(buf.String(), want) || strings.Contains(buf.String(), "sensitive") {
			t.Fatal(buf.String())
		}
	}
	observe("insufficient startup history")
	if err := cmd.Flags().Set("capacity-start", "2s"); err != nil {
		t.Fatal(err)
	}
	observe("potential saving 8s")
	p.Autoscaling.Enabled = new(false)
	observe("")
	p.Autoscaling.Enabled = nil
	if err := cmd.Flags().Set("builder", "a"); err != nil {
		t.Fatal(err)
	}
	observe("")
}
