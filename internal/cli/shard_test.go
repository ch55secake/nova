package cli

import (
	"context"
	"errors"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
)

func TestShardFallbackStaysWithinPlan(t *testing.T) {
	a := shardHost{name: "a", slots: 1, builder: config.Builder{Fallback: "b"}}
	b := shardHost{name: "b", slots: 1, builder: config.Builder{Fallback: "c"}}
	hosts := availableShardHosts([]shardHost{a, b})
	if len(hosts) != 2 || hosts[0].builder.Fallback != "b" || hosts[1].builder.Fallback != "" {
		t.Fatalf("chained fallback: %+v", hosts)
	}
	b.builder.Fallback = "a"
	hosts = availableShardHosts([]shardHost{a, b})
	if len(hosts) != 2 || hosts[1].builder.Fallback != "a" {
		t.Fatalf("lost reverse fallback: %+v", hosts)
	}
	hosts = availableShardHosts([]shardHost{{}, b})
	if len(hosts) != 1 || hosts[0].builder.Fallback != "" {
		t.Fatalf("retained failed primary: %+v", hosts)
	}
}

func TestShardsDistributeAndRetainFailures(t *testing.T) {
	hosts := []shardHost{{name: "a", slots: 2}, {name: "b", slots: 1}}
	results := scheduleShards(t.Context(), hosts, 5, func(i int, h shardHost) shardResult {
		r := shardResult{run: build.Run{Builder: h.name, Status: "succeeded"}}
		if i == 0 || i == 4 {
			r.run.Status = "failed"
			r.err = ExitCode(17)
		}
		return r
	})
	if results[0].run.Builder != "a" || results[1].run.Builder != "b" || results[2].run.Builder != "a" || results[0].err != ExitCode(17) || results[4].err != ExitCode(17) || results[3].run.Status != "succeeded" {
		t.Fatalf("%+v", results)
	}
}

func TestShardsRetainPendingCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	preflight := errors.New("working directory unavailable")
	results := scheduleShards(ctx, []shardHost{{name: "pinned", slots: 1}}, 4, func(i int, h shardHost) shardResult {
		if i > 0 || h.name != "pinned" {
			t.Errorf("unexpected dispatch %d %s", i, h.name)
		}
		cancel()
		return shardResult{err: preflight}
	})
	if len(results) != 4 || results[0].err != preflight || results[0].run.Status != "failed" {
		t.Fatalf("%+v", results)
	}
	for _, r := range results[1:] {
		if r.run.Status != "cancelled" || r.err != context.Canceled {
			t.Fatalf("%+v", r)
		}
	}
}
