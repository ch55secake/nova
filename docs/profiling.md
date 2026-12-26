# Build profiles

`nova history show ID` separates worker setup from process wall time and
shows CPU time, average cores, maximum resident set size and memory pressure
at launch or exit. These are also in `usage` on JSON result events. A
cache restore without a process has no sample. CPU includes waited children
where the OS accounts them, but can miss work done by a separate compiler
daemon. Max RSS is the OS high-water mark, **not** the total resident memory
of parallel compilers. Nova stores the sample and opaque repository identity
locally. Use the adapter below for finer stages.

`nova run --profile -- COMMAND` opts a single command into span collection.
Find its ID in `nova history` and run `nova history show ID`. The report is
local and works after the builder disconnects. Queue, sync, execution,
retrieval and total remain the measured build timings. A command without
instrumentation has one opaque execution interval. Nova never parses logs
to guess what the command did.

## Adapter contract

When `NOVA_PROFILE` is set, write one JSON array **in place** to that
precreated private file before exiting. Coordinate parallel producers in
the adapter. Use one monotonic clock with zero at adapter start. Example:

```json
[
  {"id":1,"stage":"build","start_ns":0,"duration_ns":9000000},
  {"id":2,"parent":1,"stage":"compile","start_ns":0,"duration_ns":5000000,"after":[]},
  {"id":3,"parent":1,"stage":"compile","start_ns":0,"duration_ns":6000000,"after":[]},
  {"id":4,"parent":1,"stage":"link","start_ns":6000000,"duration_ns":3000000,"estimate_ns":4000000,"after":[2,3]}
]
```

Covered time is the union of intervals (9 ms). The longest declared chain
is 3 → 4 (9 ms). Its weight is measured work on that chain, excluding
gaps. Neither the enclosing build nor the 4 ms estimate adds to it.
Independent spans can overlap. Coverage excludes gaps and may be shorter
than worker execution, which includes process startup.

- Use unique positive integer IDs, nonnegative offsets (default zero),
  positive measured durations and optional nonnegative estimates, all in
  integer nanoseconds. Intervals must fit inside execution.
- `parent` identifies a strictly enclosing interval. `after: []` declares a
  dependency root. List only declared predecessors that finished by this
  span's start. Omitted or null `after` means unknown ordering; these spans
  count toward coverage only. With no declared nodes the path is unknown.
- Stages: `setup`, `generate`, `build`, `compile`, `link`, `lint`, `test`,
  `package`, `other`. Use numeric IDs unrelated to workload data. No labels,
  commands, environment, paths or log fields are accepted. Ordinary command
  history and `--compact` logs have their usual independent retention.
- Limit: 1 MiB and 4,096 spans. Invalid reports produce a generic diagnostic
  and opaque timing without changing the command result. The worker removes
  the file on return. With profiling off Nova creates no timing file and
  stores no profile row.

## Reproduce the baseline

Keep the revision, toolchain, platform, builder, input files, concurrency
and cache policy fixed for comparisons. Record competing load and check
success and equivalent outputs first. Run from the respective project roots:

```sh
nova bench --count 3 --edit cmd/nova/main.go --target-env GOCACHE \
  --toolchain 'go version' -- go build -o /dev/null ./cmd/nova
nova bench --count 3 --edit apps/cli/src/main.rs --target-env CARGO_TARGET_DIR \
  --toolchain 'nix develop -c rustc -Vv' -- nix develop -c cargo build --quiet --locked -p caelum-cli
```

Each round starts with empty tool outputs, repeats unchanged, then appends
a newline remotely. Dependency downloads and OS caches can stay warm.
Queue and sync occur once per series. For concurrency, launch two copies of
`nova run --profile -- go build -o /dev/null ./cmd/nova` simultaneously
from the same checkout. Record both IDs; use earliest start to latest finish
for pair wall time. Sum execution only as worker occupancy, never as CPU
time or pair latency. Repeat without `--profile` for a matched comparison.

To isolate worker overhead, including process startup, file handling and
event encoding but excluding SSH and client history:

```sh
nova go test ./internal/worker -run '^$' -bench '^BenchmarkProfile$' \
  -benchmem -benchtime=250x -count=5
```

For the pre-change control copy `internal/worker/profile_test.go` to the
base revision, remove the `req.Profile` assignment and select
`-bench '^BenchmarkProfile$/off'`.

## Feedback benchmarks

Run these on any supported builder. The CLI and transport benchmarks use
the embedded worker and loopback SSH fixtures, with no registered fleet
inside the benchmark. Build the workers in the same workspace as the tests.

```sh
nova run -- sh -c 'make workers && go test ./internal/remote ./internal/cli -p 1 -run "^$" -bench "^Benchmark(Standalone|GraphSnapshots|CheckStrategies|AffectedFeedback)$" -benchtime=3x -count=3'
nova go test ./internal/worker -run '^$' -bench '^BenchmarkLightAdmission$' -benchtime=3x -count=3
```

- `Standalone` compares separate and combined worker startup for `true`.
  `GraphSnapshots` reports bytes uploaded per five-task batch; the first
  shared run populates the snapshot, subsequent runs reuse unchanged files.
- `CheckStrategies` runs two independent 400 ms tasks. Compare with a real
  project using `nova check --strategy serial --timings` and
  `nova check --strategy parallel --timings`. Include duplicated compilation
  and cleanup; a faster individual task need not shorten the check.
- `AffectedFeedback` edits one library used by one of twelve Python tests.
  Both modes run the changed case. The reduced mode includes discovery.
  Compare with `nova affected --timings -- go test -count=1 ./...` and
  `nova affected --timings --full -- go test -count=1 ./...` on one edit.
- `LightAdmission` compares the same ten 20 ms requests with and without
  lightweight eligibility behind two 200 ms reservations. It exercises
  real slot and replica locks with a fixed ten-CPU, 16 GiB capacity and
  immediate wakeups. Queue percentiles exclude SSH and client history.

### Feedback measurements, 2026-12-26

These are workload-specific observations. The synthetic rows use the
median of three benchmark samples; the two full-check rows are single
successful comparisons. Parallel checks used two different platforms.

| Workload | Control | Alternative |
| --- | ---: | ---: |
| Five private tasks, 200 files, separate vs shared source | 318 ms | 116 ms |
| Two independent 400 ms tasks, serial vs parallel | 850 ms | 510 ms |
| Lightweight queue, ordinary vs surplus, p50 | 248 ms | 91 ms |
| Same queue, p95 | 293 ms | 203 ms |
| Twelve Python tests, full vs affected | 808 ms | 378 ms |
| Nova `make check`, serial vs parallel | 8.5 s | 18.5 s |
| Caelum `c350bf24` full check, serial vs parallel | 253 s | 311 s |

The five-task upload fell from 4,096,000 bytes to 819,200 bytes on the
first shared run, then zero file data for unchanged sources. In eight
alternating warm `true` invocations per client on one darwin/arm64 builder,
median total time was 290 ms with 1.0.44 and 137 ms with the combined
changes; all queue times rounded to zero milliseconds.

With discovery metadata already synced, a single `cmd/nova` test edit in
Nova `5852ddb` took 2.33 s including 0.58 s of selection, versus 12.23 s
for `go test -count=1 ./...`. A CLI-only edit in Caelum `c350bf24` took
33.09 s on the first affected Cargo run (68 compilation lines), 4.16 s
on repetition, and 36.85 s for the warm workspace suite. Initial Cargo
discovery alone had taken 14.51 s including a 9.59 s sync. The reduced
runs execute fewer tests; compare them as edit feedback, not as equivalent
full verification.

### Fresh Rust worktrees

Each row ran `nix develop -c make check` on a different clean linked
worktree of Caelum `c350bf24` on the same darwin/arm64 builder. Each
uploaded 1,100 files (38,732,827 bytes) and queued for less than 1 ms.
The control used `--cargo-seed=false --sccache=false`. Both automatic
runs restored a private seed and configured sccache. The seed-only run
used `--sccache=false` with a matching donor.

| Policy | Total | Sync | Worker setup | Process | Accounted CPU | Cargo compiling / checking lines |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Both off | 227.92 s | 11.38 s | <1 ms | 216.11 s | 1,621 s | 423 / 295 |
| Automatic, concurrent Rust build | 287.75 s | 10.62 s | 578 ms | 276.24 s | 736 s | 252 / 139 |
| Automatic, repeat | 214.93 s | 9.13 s | 474 ms | 205.05 s | 718 s | 252 / 139 |
| Seed only, concurrent Rust build | 251.81 s | 8.26 s | 528 ms | 242.85 s | 1,535 s | 252 / 139 |

The first automatic and seed-only runs overlapped other Rust commands
for about 110 s and 100 s respectively. Cargo issued fewer compilation
steps in every seeded run, but only the automatic repeat finished sooner
than the control. Around the repeat the shared
sccache server recorded 191 additional Rust hits and 182 misses. Those
counters include concurrent users of the server. Neither Cargo log lines
nor process CPU measure total compiler work across the daemon.

## Baseline, 2026-12-16

Medians in seconds across three rounds, with unrelated work on the fleet.
The series started together on different platforms. Compare within rows.

| Workload | Cold | Warm | Edited | Series wall | Queue | Sync | Uploaded |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Nova `06f3af6`, Go 1.26.8 linux/amd64 | 15.713 | 0.621 | 0.669 | 56.677 | 0.832 | 0.249 | 61,128 B |
| Caelum CLI `c350bf24`, rustc 1.95.0 darwin/arm64 | 58.145 | 0.683 | 0.927 | 216.257 | <0.001 | 0.905 | 2,255 B |

Worker execution was 55.355 s and 215.049 s respectively, including
setup (the Rust toolchain probe fetched Nix paths). Neither series
retrieved artifacts. Cold output reconstruction dominated both series;
the edits cost little relative to starting over. Warm Go varied from
0.609 to 3.395 s. These are builds, not full test suites. Neither compiler
cache hit counts nor CPU-seconds were measured.

Two simultaneous profiled Nova builds on darwin/arm64 with this change
and no adapter took 13.931 and 27.846 s (about 27.85 s pair wall).
Queue was 12.352 and 26.950 s, sync 94 and 92 ms, uploads 3,730 and
659 B, execution 1.181 and 0.523 s (1.704 worker-seconds combined).
Both returned opaque execution. Under this load, waiting for a slot
dominated latency. All four builds used permanent builders; fleet-wide
VM starts cannot be attributed from these timings.

Linux/amd64 worker benchmark medians (five samples of 250 launches):

| Mode | ms/command | allocations/command |
| --- | ---: | ---: |
| Before (`06f3af6`) | 1.328 | 94 |
| Disabled | 0.791 | 94 |
| Enabled, empty | 1.360 | 107 |
| Enabled, one span | 1.669 | 124 |

The disabled samples ranged from 0.588 to 1.176 ms under varying load;
the control overlapped part of the run. Treat the differences as noisy
observations, not an isolated speedup or a fixed per-command penalty.
Disabled collection showed no median allocation increase.
