# Balancing shards and graph tasks

`nova shard` and `nova graph` use recent successful timings by default.
Add `--timings` to see the decision and compare estimates with actual
durations on stderr. Use `--balance=false` for a baseline run.

```sh
nova shard --timings --shard ./internal/cli --shard ./internal/worker -- go test '{}'
nova graph --timings
nova graph --balance=false --timings
```

Item numbers are one-based positions in the original plan or shard list.
Timing rows follow priority order, not completion order. They omit command
arguments and shard values. Workload streams and normal history are separate.
Batch time runs from dispatch to final completion, excluding the initial
inventory, builder probes, planning and final graph publication. Individual
totals include setup, queue, sync, execution and retrieval. Concurrent totals
do not add up to elapsed time.

## Decisions

Nova reads at most 2,048 successful runs from the last 14 days in this
checkout and its linked worktrees, excluding artifact cache hits. A sample must match the relative
directory, exact argument array, builder and detected platform. The median
of the latest three to nine matches limits the effect of isolated outliers.
If this checkout has fewer than three matches, five to nine observations
from linked worktrees of the same repository can supply an estimate.
`--timings` labels those estimates `linked-worktree`. The two populations
are never averaged together.
The scheduler uses elapsed totals directly so a fast command with an expensive
transfer or queue can still lose to another builder.

- Missing history for any item keeps the original order. The same applies
  if history is unavailable or there are more than 1,024 items.
- When each item has an estimate, long shards go first. Graph tasks rank by
  their fastest measured total plus the largest remaining dependent rank.
  Only ready tasks run. If some eligible builders lack estimates, keep all
  lanes and omit the batch prediction rather than invent missing costs.
- With full coverage, Nova replays the original order, ranked order, ranked
  order favoring the fastest available builder, and ranked order on each
  builder that can run the whole batch. Lowest predicted elapsed time wins;
  ties favor less aggregate execution time. The original order wins exact
  ties. Eligibility, slot limits and graph placement groups still apply.
- Replay predicts a policy, not a fixed assignment. Actual completions free
  slots immediately. A worker that finishes early can take more ready work.
  A single-builder choice disables fallback for that batch.

These are historical estimates. Changes in source, caches, queue pressure
or builder load can change the outcome. No additional workload records are
written. Compare the same revision and toolchain with and without balancing.

## Deterministic replay

Run `nova go test -v ./internal/cli -run '^TestBalance'`. The synthetic
fixtures use two builders with one slot each. Each cell shows baseline →
balanced seconds. Tail is time between the last two completions; compute
is summed worker execution time, not CPU time. Replays use the same
dependency and slot admission logic as live graphs.

| Scenario | Wall | Tail | Compute |
| --- | ---: | ---: | ---: |
| Four 2s shards then one 10s shard | 14 → 10 | 10 → 2 | 18 → 18 |
| A: 12/2/2/2s, B: 4/4/4/4s | 12 → 8 | 0 → 4 | 24 → 12 |
| Three shards, A: 2s, B: 1s plus 11s overhead | 12 → 6 | 8 → 2 | 5 → 6 |
| Four equal 3s shards | 6 → 6 | 0 → 0 | 12 → 12 |
| Two 5s tasks and a 1s → 9s chain | 15 → 10 | 9 → 0 | 20 → 20 |
| Slow shard moves from fifth to fourth after learning | 12 → 14 | 6 → 10 | 18 → 18 |

The mixed-speed case finishes earlier but has a longer tail. Avoiding the
high-overhead builder costs one extra worker-second. The final replay uses
different observations from the training data: starting yesterday's long
shard first delays today's long shard by two seconds.
