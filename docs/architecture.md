# How Nova runs a build

The developer edits files locally. Nova sends the working tree to one
pre-provisioned machine, runs the existing build command there and brings
back selected outputs. A build never requires a commit or a push.

## CLI contract

```sh
nova builders add mac-builder
nova builders add linux-builder --fallback mac-builder
nova builders set mac-builder --fallback linux-builder
nova builders default mac-builder

nova make cli
nova --prefer linux-builder go test ./...
nova -b linux-builder cargo build --release
nova run -- npm run build
nova history --project nova -b mac-builder
nova history show 42
nova run --json -- cargo test -- --nocapture
```

The Go CLI uses Cobra for Nova commands. Parsing Nova flags stops at the
workload name. `nova run --` disambiguates programs whose names collide with
Nova commands. Pass arguments as an array, including empty arguments, without
joining them into a remote shell command. Run from the same relative directory
as the caller, even when syncing a larger project root.

Builder registration is local and explicit. Store SSH aliases, the default
builder and capacity limits in `nova/config.toml` under `os.UserConfigDir()`.
Use OpenSSH's existing host, identity and connection settings.

## Configuration boundaries

- Nova owns transport, workspace isolation, scheduling and execution. Do not
  embed a particular fleet, network, provider or project's commands in it.
- The user owns machine identities, credentials, connectivity, exclusions
  and provisioning. Only explicitly registered machines are candidates.
- A project's `nova.toml` describes workload inputs, outputs and requirements.
  It cannot register hosts, override user policy or run local provisioning hooks.

The builder provides Git, rsync and the project's toolchain in its
non-interactive SSH environment. `nova doctor` should report missing tools
and incompatible versions. A project can run `nova nix develop --command make build`
explicitly. The builder platform does not determine a cross-compiler's target.

## One invocation

1. **Resolve.** Find the project root from `nova.toml`, otherwise the Git
   worktree root, otherwise the current directory. Start with `--prefer`
   or the default builder, or pin a builder with `-b`. Record the queued
   build locally.
2. **Connect.** Probe the remote platform over SSH. If needed, upload the
   matching Go worker to a temporary file and atomically install it under
   `~/.nova/workers/<sha256>/`. Start it over SSH for this invocation.
   Versioned paths let an older build finish during an upgrade.
3. **Reserve.** The worker checks [builder capacity](configuration.md#parallel-builds)
   and acquires a slot and an exclusive workspace lock before any source
   changes. A busy worker signals once and continues waiting. For eligible
   commands the client also requests a slot on the configured fallback.
   A reserved fallback can briefly wait for a [warm primary](configuration.md#workspace-affinity).
   Only the winning reservation receives a file manifest and proceeds to
   workspace preparation. Hold both locks through artifact retrieval.
4. **Sync.** Prepare Git metadata and overlay the local files as described
   below. Abort on transfer failure rather than building a partial tree.
5. **Run.** The worker starts the process, streams output and reports its
   exit status over a versioned JSON protocol. Reserve worker stderr for
   transport diagnostics. Keep the worker alive while the client retrieves
   outputs.
6. **Finish.** On success, retrieve selected artifacts. Release reservations
   and record the result. Preserve a failing command's exit code. Report
   transfer failures separately, including when the command succeeded.

Ctrl+C requests cancellation of the remote process group. The worker must
also terminate outstanding work on control-channel loss and reap children
before releasing locks. Closing the local SSH process alone is insufficient.
The worker exits after the invocation; it needs no listening port or daemon.

### Persistent batch workers

Within one `graph`, `shard` or `bisect` invocation, sequential tasks can
reuse an idle primary worker and its SSH connection. Concurrent tasks use
separate workers. Reuse requires the same builder registration, route list
and platform constraint. The worker checks required executables on each
request, competes for a slot and workspace again, and starts a new child
process. Idle workers hold no reservations. Closing the batch closes all
its SSH streams. Artifact retrieval, overflow and speculative fallbacks
use dedicated connections.

If a reused connection fails before its first offer, Nova can reconnect:
the worker hasn't received the file inventory or permission to start.
Once execution could have begun Nova never retries the command.

`BenchmarkBatchWorkers` runs ten sequential `true` commands against a
warm worker installation with loopback SSH and no input files. Median
time per batch across three runs on an Apple M4 was 254 ms for separate
workers and 39 ms with reuse. This isolates startup from network and
source transfer costs.

```sh
make workers
go test ./internal/remote -run '^$' -bench '^BenchmarkBatchWorkers$' -benchtime=3x -count=3
```

## Builder admission

Workers on the same account lock `~/.nova/slots` for one admission decision
at a time. A worker that cannot run creates a numbered, locked `wait-*`
ticket before sending `busy`. It releases the directory lock before any
client I/O or sleep. New arrivals check the same queue as returning waiters.
Tickets carry the worktree lock directory, requested job limit and a hash
of the submitting hostname, independent of the session or checkout. The
worker rechecks automatic capacity on each turn. Among jobs able to take
both a slot and a replica, the least recently served host goes first, with
ticket order breaking ties. The `turns` file tracks recent admissions for
the current queue. An unreadable record falls back to ticket order. The
front waiter from each host uses the short retry interval.

The worker removes its ticket on admission, cancellation or a lost builder
race. If it crashes, the next worker can lock and discard the abandoned
ticket, even if it was only partly written. Slot and replica file locks
remain authoritative across upgrades. When an unlabelled ticket is present
the queue uses arrival order, so an older worker cannot wait for a newer
worker that's waiting for it.

### Pressure across clients

After a busy offer and a busy or unavailable fallback, eligible clients
without a warm lease poll one permanent worker over the reservation stream.
With two busy candidates the first builder name in lexical order owns the
poll, independent of preference. The worker timestamps the first poll on
the locked ticket. A digest groups matching builder pairs, providers,
platforms, pressure thresholds and observation modes. With `min_queued = 2`
the age of the second-oldest live registration measures sustained demand.
The builder uses its own clock, so clients don't need synchronized clocks.

If demand is split across machines, only the origin of the oldest eligible
non-short ticket gets the shared signal. The client rechecks under its
local provider lock before starting a VM. The poll carries no source
inventory. A failed overflow withdraws demand while keeping the build
queued. A permanent reservation ends the polls before sync.

In a Linux/amd64 comparison, two clients with separate homes and histories
preferred opposite ends of a pair of blocked single-slot builders. A local
SSH stand-in supplied distinct origin IDs. Both clients used `min_queued = 2`,
`pressure_duration = "15s"` and `max_wait = "45s"`. The first completion
released the permanent slots. On `c3dee32` both clients requested a mock VM
after 45.02 s. With shared pressure one requested a VM after 15.01 s and
the other ran on a permanent builder. This measures time from confirmed
contention to a start request, excluding real provider startup.

### Measuring queue fairness

`BenchmarkAdmissionOrder` queues 20 workers behind a held slot, waiting for
each `busy` response before submitting the next. It counts each pair admitted
in reverse order as one overtake (190 possible) and measures waits from
slot release. Run it with:

```sh
go test ./internal/worker -run '^$' -bench '^BenchmarkAdmissionOrder$' -benchtime=1x -count=3
```

`BenchmarkHostTurns` submits 16 requests followed by four more, measuring
the wait from release to the first of the last four. With all requests
sharing an origin, that request ran 17th. With a second origin it ran
second. Median waits across five bursts on a Linux/amd64 Boat worker were
90.5 ms and 10.4 ms respectively. This measures scheduling and lock handoff
with no workload time. The single-origin ordering benchmark had no overtakes.

```sh
go test ./internal/worker -run '^$' -bench '^BenchmarkHostTurns$' -benchtime=5x
```

For end-to-end timings, use the [burst fixture from #82](https://github.com/ch55secake/nova/blob/dd610ae565318c2a83df6ac5da7856ea1df443e8/internal/remote/burst_test.go)
in `internal/remote/`. It starts real workers with separate temporary homes
behind local SSH stand-ins. Each check sleeps for 50 ms and automatically
competes for two single-slot builders. In the saturated cases, long jobs
hold both slots for two seconds. The clock starts at submission of the
checks; first result and total include startup and execution.

```sh
make workers
go test ./internal/remote -run '^$' -bench '^BenchmarkQueueBurst$' -benchtime=1x
```

In three interleaved runs on one Apple M4, the ordered test saw 87, 106
and 72 overtakes on `5e5b0c7` and zero in all three runs with tickets.
For the end-to-end fixture, each cell shows the median of the three runs
in milliseconds, **before → after**. Queue percentiles cover checks only.

| Scenario | Queue p50 | p95 | Max | First result | Total |
| --- | ---: | ---: | ---: | ---: | ---: |
| Idle, 1 check | <1 → <1 | <1 → <1 | <1 → <1 | 103 → 104 | 103 → 104 |
| Idle, 20 checks | 487 → 336 | 915 → 625 | 986 → 691 | 142 → 149 | 1170 → 870 |
| Saturated, 1 check | 2044 → 2013 | 2044 → 2013 | 2044 → 2013 | 2136 → 2105 | 2136 → 2105 |
| Saturated, 20 checks | 2426 → 2246 | 2857 → 2607 | 2925 → 2609 | 2092 → 2099 | 3104 → 2784 |
| Failed overflow, 20 checks | 2428 → 2257 | 2855 → 2598 | 2923 → 2606 | 2099 → 2108 | 3105 → 2780 |
| Warm overflow, 20 checks | 1072 → 790 | 1931 → 1438 | 1937 → 1523 | 308 → 313 | 2102 → 2023 |

The saturated burst finished 320 ms sooner despite a 7 ms later first
result. Both versions still had to wait for capacity. A free fallback
returned a result in 109 ms with either version. One below the free-space
floor or missing a required tool still left the check waiting for the
primary. These timings include the retry interval changes as well as
ordering; the overtake count isolates fairness.

### Measuring early overflow

`BenchmarkOverflowTrigger` seeds three successful cold starts and three
permanent waits for one command. Synthetic history models 4 s startup,
30 s queueing and 11 s for sync and execution. With one required waiter
and a 3 s pressure threshold, the median time to complete a mock provider
handoff dropped from 3.032 s to 1.029 s across three runs on one Apple M4.
This measures the trigger and local hooks, not the performance or cost of
a live VM. Run with:

```sh
go test ./internal/cli -run '^$' -bench '^BenchmarkOverflowTrigger$' -benchtime=1x -count=3
```

## Worktrees and caches

Ordinary runs overlap file inventory with a read-only SSH greeting.
The remote shell selects the locally computed worker digest for the
live platform and checks required tools and the executable checksum.
The same worker then handles reservation, sync control and execution.
A miss uses normal deployment. Alternate routes still race read-only
platform probes. No inventory, reservation or workload starts on a
failed scan. Provider leases and shared-result requests use dedicated
deployment. `BenchmarkStandalone` compares warm startup paths over
loopback SSH without source files.

Key persistent workspaces by client identity, repository and canonical local
worktree path. For plain directories use the canonical project path. A branch
switch reuses the workspace; two linked worktrees get separate directories
even if they point at the same commit. For overlapping builds from one
worktree, lock the lowest free replica, preferring the original workspace.
Its index is independent of the builder slot. The client and worker both
derive the transfer path from the worktree ID and replica index.

For Git projects, transfer missing objects directly from the local repository
to `refs/nova/source` in the workspace repository. Set its detached HEAD to
the local revision without checking out over the synced files. Never copy the
local `.git` directory or a linked worktree's `.git` pointer. This preserves
`git rev-parse --show-toplevel` and `git rev-parse HEAD` for packaging scripts.

Use the revision as the index for an unstaged repository root. For staged
changes or a nested project root, send filtered `git ls-files --stage -z`
entries to the selected worker. Stream staged blobs in a Git pack to its
reserved replica. Rebuild the index with `git update-index --index-info`
after sync, including when the local index has been emptied.

Use incremental rsync to overlay tracked working files and non-ignored
untracked files. If a file has both staged and unstaged edits, build its
on-disk contents. Preserve executable bits and symlinks. Remove previously
synced sources that disappeared, including renamed files, without deleting
remote Git metadata or generated caches. The worker records a source manifest
outside `src/` before each upload so the next run can reconcile even a partial
transfer. It starts the command only after the client confirms successful sync.
Plain directories skip Git preparation.
Index flags such as intent-to-add, submodules and Git LFS handling are outside the first MVP.

### Incremental source sync

Use Git's NUL-delimited inventory directly. Check each listed path and
parent once, including deletions and directories replaced with symlinks.
Plain projects still walk the directory tree. If the reserved replica's
inventory is byte-identical, skip rebuilding and replacing `files.json`.

On a warm, tracked workspace, the client and worker independently hash
regular files after reservation. The worker returns SHA-256 checksums in
manifest order over the existing control stream. Compare contents, mode
and modification time to whole seconds. Only the client selects rsync
arguments. No matching file needs a second scan by rsync. If everything
matches, skip that SSH connection entirely.

Compare at most 16,384 entries and read at most 64 MiB per side. A zero
digest marks a file for normal rsync, including symlinks, read errors
and files larger than 1 MiB. Cold or disposable workspaces, larger
inventories and snapshots use the normal transfer. Missing Git objects
and staged blobs still transfer independently of the working files.

`BenchmarkSourceSync` compares normal rsync and checksum filtering on
the same warm replica. It scans 1,000 regular 4 KiB files across 50
directories and runs `true` over loopback SSH, excluding deployment.
Median times across three runs of five iterations on an Apple M4 were
113 → 54 ms unchanged and 105 → 64 ms with a same-size edit. Both paths
transferred zero and one file respectively. The checksum message adds
32 bytes per file before JSON encoding; network cost depends on the link.

The separate `BenchmarkGitInventory` measures processing an existing Git
listing. In a paired run with 1,000 listed files and 10,000 ignored
siblings, direct lookup took 1.6 ms versus 5.8 ms for a second walk.
With no ignored files the walk was faster (1.1 ms versus 1.6 ms).

```sh
make workers
go test -p 1 ./internal/workspace ./internal/remote -run '^$' \
  -bench '^(BenchmarkSourceSync|BenchmarkGitInventory)$' -benchtime=5x -count=3
```

Keep Rust `target/` and installed project dependencies local to each remote
worktree. Let Cargo and Go share their normal per-user download caches and
Go build cache. With [Cargo seeding](configuration.md#seeding-a-new-cargo-target)
enabled, the selected worker can populate a missing target after sync. It
takes an idle donor's replica lock without waiting, rechecks compatibility,
then clones cache files into a staging directory. A single rename publishes
the private target. The worker releases the donor lock before starting the
command; each workspace keeps independent build locks.

## Project configuration and artifacts

Example `nova.toml` for Example:

```toml
[sync]
exclude = ["target/", "node_modules/"]

[[artifacts]]
command = ["make", "cli"]
paths = ["target/debug/example"]

[[artifacts]]
command = ["make", "app"]
paths = ["target/aarch64-apple-darwin/release/bundle/macos/Example.app"]

[[artifacts]]
command = ["make", "build"]
paths = [
    "target/debug/example",
    "target/aarch64-apple-darwin/release/bundle/macos/Example.app",
]
```

Match the complete workload argument array exactly. With no matching rule,
stream results only. `nova run --artifact bin/nova -- make build` overrides
the configured paths; `nova run --no-artifacts -- make build` skips retrieval.
Sync exclusions apply to uploads, so `target/` can still supply artifacts.
Retrieve files or directories at their project-relative paths, preserve
permissions and reject paths that escape either root.

For a [single large file](configuration.md#build-artifacts), the worker's
successful JSON exit event offers the file size, permissions and timestamp.
After the event's newline the same stream carries a bounded binary index of
chunk sizes and SHA-256 digests. Both sides find boundaries from the file
contents using a rolling Gear hash. The client indexes the previous file
under the destination lock, sends one request marking missing chunks, and
reads those chunks in order as one DEFLATE stream. If all chunks are local
it skips the request. The client verifies both reused and received bytes
while assembling the staged file. Without a file offer it runs rsync into
the same staging area. Closing stdin releases the reservation in either case.

## Output and history

In terminal mode, the CLI streams the command's stdout and stderr separately.
In `--json` mode, stdout carries only [NDJSON build events](events.md).
The CLI versions this public format independently of the worker protocol.
The worker reports the reserved workspace root so consumers can map
diagnostics to the local worktree without Nova rewriting compiler output.
Nova and transport diagnostics go to stderr in both modes.

The CLI records [local history](configuration.md#local-build-history) using
`database/sql`, `modernc.org/sqlite` and WAL mode. Each phase transition
updates the same build ID in a short write. The worker reports lock wait
and process duration, so these measurements don't depend on clock agreement
between the client and builder. Active rows carry the local client's PID.
When opening history, Nova marks rows whose client has exited as interrupted.
