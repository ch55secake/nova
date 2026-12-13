package cli

import (
	"context"
	"testing"

	"github.com/ch55secake/nova/internal/build"
)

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
	results := scheduleShards(ctx, []shardHost{{name: "pinned", slots: 1}}, 4, func(i int, h shardHost) shardResult {
		if i > 0 || h.name != "pinned" {
			t.Errorf("unexpected dispatch %d %s", i, h.name)
		}
		cancel()
		return shardResult{run: build.Run{Status: "failed"}, err: ExitCode(7)}
	})
	if len(results) != 4 || results[0].err != ExitCode(7) {
		t.Fatalf("%+v", results)
	}
	for _, r := range results[1:] {
		if r.run.Status != "cancelled" || r.err != context.Canceled {
			t.Fatalf("%+v", r)
		}
	}
}
