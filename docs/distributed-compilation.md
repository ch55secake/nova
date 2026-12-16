# Should Nova split a compiler invocation?

**No by default.** Keep a warm build directory, use the compiler's own
parallelism and cache, then distribute independent jobs. The experiments
below are opt-in research fixtures. They don't intercept user commands,
change routing, start VMs or require a new service.

## What could own distribution?

| Approach | Setup and portability | Operational cost and fit |
| --- | --- | --- |
| [Distributed sccache](https://github.com/mozilla/sccache/blob/main/docs/Distributed.md) | Compiler wrapper, scheduler, authenticated sandboxed build servers and cached toolchain archives. Linux can package toolchains; macOS cross-compilation needs an explicit server-side toolchain. | Best next trial for a homogeneous Linux fleet already running the [services](https://github.com/mozilla/sccache/blob/main/docs/DistributedQuickstart.md). Account for archive creation, server storage, certificates, sandbox support, idle services and failure fallback. A cache hit alone is not distributed execution. |
| [Remote Execution API v2](https://github.com/bazelbuild/remote-apis/blob/main/build/bazel/remote/execution/v2/remote_execution.proto) | A build system declares commands, environments, Merkle input roots, execution platforms, tools and outputs. Workers need matching images or content-addressed toolchains. | Good when a project already owns hermetic actions and a CAS, action cache, scheduler and executors. Reconstructing these from arbitrary shell commands isn't reliable. Servers may execute an action multiple times; cancellation support varies. Don't submit arbitrary side-effecting commands. |
| Explicit adapter + [Nova graph](graphs.md) | Preinstall suitable compilers. Declare generated inputs, independent object batches and a final link. No persistent scheduler. | Lowest setup for an audited target. Each task pays for its own reservation, snapshot, sync and possibly retrieval. Intermediate bytes travel through the client. No automatic include scanner, toolchain shipping or object reuse in disposable tasks. |

Both installed sccache 0.17.0 clients reported distribution disabled and
neither had a build server on PATH. The measurements use local sccache
and the fixtures below, not an inferred sccache-dist or REAPI speedup.

## Compatibility and failure contract

- The host runs generators, compiler plugins, Cargo build scripts and
  procedural macros. Target objects belong to the final linker. Match the
  target triple, ABI, CPU features, flags, compiler/runtime compatibility,
  headers, SDK, dependencies and effective environment. LTO and compiler
  metadata require an exact compatible toolchain, not just equal OS names.
- The C++ fixture makes one narrow exception to same-host placement.
  Linux GCC and Apple Clang targeting Linux emit freestanding x86-64
  relocatables. No headers, exceptions, RTTI, stack protector, LTO, C++
  objects or runtime cross the boundary. Only `extern "C"` functions over
  32-bit unsigned integers cross it. Check the target before compilation
  and ELF class, endian, type and machine before forwarding and linking.
  The ELF check alone cannot establish ABI compatibility. Never reuse
  `portable = true` for an arbitrary project.
- The same frozen seed deterministically generates each source on its
  compiler host. A real generator with external inputs must finish on the
  coordinator first; forward its complete declared outputs or keep that
  dependency group together. Linux owns `main`, final link and execution.
  An independent Python evaluator checks the result after every link.
- Nova streams diagnostics, blocks the join on failure, signals process
  groups on cancellation and publishes only after graph success. An injected
  `#error` in unit 1 reached stderr, returned 1 and blocked verification.
  Interrupting a running graph returned 130 without publishing either batch.
  Never rerun the original workload after dispatch. Unknown workloads keep
  their existing invocation; an explicitly requested incompatible graph
  should fail before compiling rather than silently substitute a builder.

## Rust: keep Cargo in control

The external workload was Caelum `c350bf24`, `caelum-cli` and its dependency
closure (205 non-fresh Cargo artifact events on a clean target). Both
builders had rustc 1.97.1, but Darwin arm64 used LLVM 21.1.8 and Linux
x86-64 used LLVM 22.1.6 with different native sysroots. Neither provided
the other's matching target toolchain. **No Rust object crossed hosts.**
The distributed candidate is a same-machine staging experiment, not a
measurement of additional CPU capacity or network performance.

The [research wrapper](../contrib/experiments/cargo_units.py) delegates
native registry library leaves with no externs, `OUT_DIR` or explicit
target to a rustc child with private outputs. It copies back metadata before
announcing it to Cargo for pipelining, remaps staging paths and preserves
jobserver descriptors. Cargo still schedules all dependencies. Scripts,
macros, workspace crates, generated-input consumers and final links stay
on the original path. This filter is **not** a hermetic input detector:
even a leaf can read arbitrary files through `include!` or environment
macros. The experiment shares the original filesystem and compiler. Do
not turn this filter into a network allowlist.

Seconds per Cargo command on the 10-CPU Mac, **wall / child CPU**. Each
mode started with an empty target, then built unchanged, then appended a
newline to the CLI entry point. Registry inputs were already available.

| Mode | Cold target | Warm | Edited |
| --- | ---: | ---: | ---: |
| Native Cargo | 37.118 / 299.137 | 0.190 / 0.184 | 0.391 / 0.668 |
| Private leaf staging | 38.863 / 309.327 | 0.191 / 0.185 | 0.418 / 0.701 |
| Populated local sccache | 23.679 / 146.743 | 0.186 / 0.197 | 0.504 / 0.817 |

Filling the private cache from empty cost 42.343 s / 313.268 CPU s
(198 misses). After deleting the target, sccache reported 173 Rust, 14
C/C++ and 11 assembler hits. It also reported two failed compiler calls in
each clean build; Cargo succeeded. Hits exclude non-cacheable calls.
The warm and edited phases had zero hits: Cargo rebuilt zero and one
artifact respectively. All ten binaries returned the same `--version`
output digest prefix `5ab086ae242b`; this is a smoke check, not binary
equivalence. Wall excludes cache service startup/shutdown and that check;
CPU includes the private foreground server and its children.

The staged run delegated 62 units and copied **53,535,726 bytes** on the
cold path. None qualified on the warm or edit paths. No unit was compiled
twice by the adapter. The longest delegated interval was 5.691 s, not
necessarily on the critical path. End-to-end staging added 1.745 s and
10.190 CPU s versus native. At 100 Mbit/s just the uncompressed output
would occupy a link for 4.28 s before protocol, inputs or tools; only
non-overlapped time adds to latency. Even ignoring transfers, another
worker would have to cut 15.184 s from this staged build to beat the
populated cache. The entire Nova session was 149.207 s including 1.823 s
of sync (5,971 changed bytes; first snapshot 38,738,448 bytes), under
1 ms queued. No workspace or dependency changed in the external checkout.

## C++: two physical builders

Eight generated translation units, `-O2`, 400 or 2,400 functions per
unit. Each row shows **CLI wall / aggregate workload CPU seconds** on
2026-12-16, one observation per condition. Wall includes discovery,
queue, source sync, execution, intermediate retrieval, link and result
check. CPU sums Python and compiler/linker children, excluding Nova, SSH
and rsync. The Linux builder exposed 12 CPUs; use eight compiler jobs for
both single-host baselines, four per host for the split. The single-host
compiler is GCC 13.3; the Mac cross-compiler is Apple Clang 17.

| Functions/unit | Placement | Cold | Unchanged | Edit one unit |
| ---: | --- | ---: | ---: | ---: |
| 400 | Linux, no reuse | 1.238 / 3.317 | 0.785 / 3.307 | 0.890 / 3.317 |
| 400 | Linux, object cache | 0.828 / 3.329 | 0.328 / 0.108 | 0.820 / 0.428 |
| 400 | Split 4 + 4 | 1.261 / 1.863 | 1.235 / 1.920 | 1.410 / 1.875 |
| 400 | All cross, Linux link | 1.537 / 0.833 | 1.085 / 0.821 | 0.909 / 0.828 |
| 2,400 | Linux, no reuse | 3.582 / 20.005 | 3.341 / 20.278 | 3.180 / 19.948 |
| 2,400 | Linux, object cache | 3.409 / 19.881 | 0.403 / 0.129 | 2.327 / 2.105 |
| 2,400 | Split 4 + 4 | 3.007 / 9.531 | 3.033 / 9.611 | 3.156 / 9.629 |
| 2,400 | All cross, Linux link | 1.349 / 3.510 | 1.422 / 3.518 | 1.331 / 3.510 |

Cold means no prior reusable fixture objects, not a cold OS or SSH
connection. The cache is a local fixture-only object store with a fixed
compiler installation; it compiled 8, 0 and 1 units, always relinking.
The uncached and disposable graph modes compiled all eight each time:
no duplicate units *within* a run but eight and seven avoidable recompiles
on the warm and edit paths. Verified results before/after the edit were
3897242317/1417874527 and 4142277204/1294564693 respectively.

The large cold split beat native by 575 ms, but sending **all** the
compilation to the faster toolchain saved another 1.658 s. The apparent
gain isn't evidence that splitting itself helps. With Linux restricted
to four jobs the same large cold comparison looked much better (4.467 s
vs 3.032 s). Always compare against available local parallelism and the
fastest eligible placement. Differences in generated code, system load
and SSH setup preclude a general CPU-efficiency claim.

### Cost and break-even

Use `max(branch completion) + join + setup` for the split, including queue,
sync and retrieval on each branch. Compare against the **best** equivalent
unsplit or cached path. Don't add concurrent queues or count link time
twice. On the larger cold run:

- Native work took 2.927 s. The split compute path took
  `max(2.058, 0.318) + 0.056 = 2.114 s`: 813 ms saved before overhead.
  Observed extra overhead vs native was 238 ms. The Mac queued 1.145 s
  but its branch still completed in 1.909 s vs Linux's 2.435 s. With the
  join at 335 ms and setup about 237 ms, the slower branch must finish
  within 3.010 s to beat native, or 777 ms to beat all-cross.
- Native and cross objects totaled 1,535,024 bytes. Retrieval and forwarding
  doubled that; three snapshots added 16,083 bytes for **3,086,131 B**
  of rsync payload vs 5,361 B for the first native build. The all-cross
  control moved 2,233,224 B. The small split moved 535,728 B. These are
  Nova transfer counters, not encrypted wire bytes. The control plan was
  added after the split measurements, changing snapshot size slightly.
- The small cold compute saving was only `0.521 - (0.346 + 0.052) =
  0.123 s`, less than 146 ms extra overhead. Warm object reuse beat both
  graphs at both sizes. No VM was started; boot and toolchain transfer would
  need to fit the same budget.

## Reproduce

Use a Nova CLI with `graph`, Python 3, and the indicated compilers on
the default builder and its direct fallback. From a fresh standalone copy
of [the C++ fixture](../contrib/experiments/cpp), outside other Git roots:

```sh
for value in 1 1 2; do
  printf '%s\n' "$value" > seed
  time nova run --platform linux/amd64 -- python3 units.py single
  time nova run --platform linux/amd64 -- python3 units.py cache
  time nova graph --balance=false --timings
  time nova graph --balance=false --timings --plan cross.toml
done
```

Repeat in a fresh directory with `WIDTH = 2400` in `units.py`. Append
`4` to `single` for the restricted baseline. Inspect `nova history show ID`
for transfer counters; the task summaries name the IDs. Use a fresh path
to reset the workspace object cache. The driver assumes a fixed environment
and dedicated scratch workspace; it isn't a reusable cache implementation.

For Rust, use a disposable archive with a root `nova.toml`, offline Cargo
dependencies already fetched, Python 3.10+, rustc/Cargo 1.97.1 and sccache
0.17.0. Start without existing wrappers or server overrides. From Nova:

```sh
scratch=$(mktemp -d)
git -C /path/to/caelum archive c350bf24 | tar -xf - -C "$scratch"
install -m 755 contrib/experiments/cargo_units.py "$scratch/units.py"
cd "$scratch"
nova --compact run -- python3 units.py caelum-cli caelum apps/cli/src/main.rs
```

Read the JSON lines in `nova history logs ID`. The wrapper edits only the
remote scratch source and restores it between modes. The cache measurement
uses a short-lived private server and a temporary target and socket. The
executable must support `--version`. Never include these fixtures in a
normal build or CI dependency chain.

**Decision:** retain explicit graphs for audited coarse work. Revisit a
compiler adapter only with a matching target fleet, a measured backlog of
uncached independent work, and repeatable end-to-end gains over both warm
reuse and the fastest single placement. A real two-host Rust run remains
unmeasured; use matching rustc, sysroot and linker images before attempting it.
