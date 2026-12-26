# Task graphs

## Adaptive checks

`nova check` reads `nova.check.toml` using the graph syntax below.
Add an equivalent top-level `serial` argv to compare the graph against
a single ordinary command. Run from the project root. Without `serial`
Nova always runs the graph. Adaptive plans can use intermediates but
cannot publish outputs. `nova make check` still invokes Make directly.

```toml
serial = ["nix", "develop", "-c", "make", "check"]

[[tasks]]
id = "structure"
argv = ["nix", "develop", "-c", "make", "structure"]
portable = true

[[tasks]]
id = "format"
argv = ["nix", "develop", "-c", "make", "format"]
portable = true

[[tasks]]
id = "lint"
depends = ["structure", "format"]
argv = ["nix", "develop", "-c", "make", "lint"]
cache = "cargo"

[[tasks]]
id = "test"
depends = ["structure", "format"]
argv = ["nix", "develop", "-c", "make", "test"]
cache = "cargo"
```

Use `nova check --explain` offline, `--timings` to see the decision
and task times, or `--profile` for tool spans. `--strategy auto` starts
serial and samples the less-observed strategy until each has at least
three successes. It then requires parallel to win by more than 5% and
100 ms. Compare manually with `--strategy serial` and `--strategy parallel`.
Each invocation runs just one strategy. A failed parallel check returns its
failure and puts that plan on a 30-minute serial cooldown for later auto
runs. A successful explicit parallel run ends the cooldown early. Cancelled
checks do not count. The median includes setup, queue,
task execution and cleanup, using the last nine successful samples per
mode over 14 days for this checkout, plan, builder configuration and flags.
The graph scheduler still chooses among compatible builders. Only declare
equivalent checks; a graph may finish independent tasks after failure.

## Declaring a graph

Use `nova graph` when you know which commands can overlap and which outputs
they exchange. Put the plan in `nova.graph.toml` at the project root. Use
`nova graph --plan path/to/plan.toml` for another file, or pipe an adapter's
TOML to `nova graph --plan -`. Plans run commands, so use trusted plans.

```sh
nova graph --explain  # validate locally; no SSH or builder required
nova graph
```

For example, this graph generates one input, runs two consumers in parallel
when slots permit, then collects their results. Add `out/` to `.gitignore`
or `[sync] exclude` in `nova.toml` so previous results stay out of the source
inventory.

```toml
[[tasks]]
id = "seed"
argv = ["sh", "-ec", "mkdir -p out; printf test > out/seed"]
outputs = ["out/seed"]
portable = true

[[tasks]]
id = "left"
depends = ["seed"]
inputs = ["out/seed"]
argv = ["sh", "-ec", "cat out/seed > out/left"]
outputs = ["out/left"]
portable = true

[[tasks]]
id = "right"
dir = "sub"
depends = ["seed"]
argv = ["sh", "-ec", "cat ../out/seed > ../out/right"]
outputs = ["out/right"]
portable = true

[[tasks]]
id = "join"
depends = ["left", "right"]
argv = ["sh", "-ec", "cat out/left out/right | tee out/result"]
requirements.tools = ["tee"]
outputs = ["out/result"]
```

## Contract

Set `cache = "cargo"` on a Rust task to retain a private dependency seed
between successful graph runs. This needs a Git root, root manifests and
lockfile, and copy-on-write support. The key covers the repository, task
ID, argv, working directory, tools, manifests and toolchain inputs. Only
eligible external dependency libraries, fingerprints and finalized rustc
incremental data from `target/debug` persist, under the workspace budget.
An occupied cache, incompatible inputs or unavailable cloning gives a
normal cold run. Cargo still runs; a previous output cannot satisfy an
artifact request. Go already uses its per-user toolchain cache.

- `id` is unique and case-sensitive. Use letters, digits, `_`, `-` and `.`,
  starting with a letter, digit or `_`. `argv` is an exact argument array;
  only an explicit shell interprets shell syntax. `dir` defaults to `.`.
  All paths in the plan are project-relative, even with a different `dir`.
- `depends` lists prerequisite IDs, including forward references. `inputs`
  optionally checks for source files, source directories or exact outputs
  of direct prerequisites. It does not filter the snapshot or infer edges.
  Every task sees the full frozen source and all direct prerequisite outputs.
  Declare a direct edge for any earlier result you need.
- `outputs` owns files or directory trees. Overlapping owners, source
  collisions, missing dependencies, cycles and conflicting placement
  requirements fail before dispatch. The worker verifies outputs on
  success. Nova stages them privately on the client, forwards them to
  dependants and installs them in the checkout only after all tasks succeed.
  As for ordinary artifact retrieval, existing directories are merged.
- Use `intermediates = ["out/seed"]` instead of `outputs` on a
  non-portable producer for files needed only by direct consumers. The
  builder stages regular files or directories without links, checks a
  SHA-256 tree digest on each private copy, and transfers no file data
  through the client. They must have a consumer and never publish into
  the checkout. Nova removes the stage at graph exit, including on
  cancellation. An interrupted SSH cleanup can leave a private directory
  under `~/.nova/graph-stage` on the builder.
- Non-portable producers and their direct consumers share one builder.
  This constraint is transitive, including at joins. Set `portable = true`
  on a producer only if all its consumers may run elsewhere. For example,
  text is usually portable; native objects may need a matching SDK and ABI.
  Tasks always have separate disposable workspaces, even on one machine.
  Declare all required outputs; undeclared writes are discarded.
- `requirements.platform` (e.g. `linux/amd64`) and `requirements.tools`
  combine with project requirements across each placement group. Bare
  executables are checked on PATH. The selected builder and its direct
  fallback compete for ready tasks up to their slot limits; `-b NAME`
  pins the graph. `--explain` shows groups and constraints in dependency
  order. Live availability is checked only at execution.

Nova takes one local copy of the scanned working files, retaining HEAD,
the index, unstaged edits and untracked files. Multi-task graphs sync that
snapshot once on each participating builder. A fresh invocation refreshes
the worktree's stored base incrementally. Concurrent graphs can replace
one another's base; a token mismatch always forces a refresh. A task gets
a private clone (or a private copy when cloning is unavailable), including
its Git index. The snapshot lock is released before execution. Storage
limits cover the persistent base. For short commands, large outputs or
steps sharing a warm build
directory, a single ordinary command may be faster.

`BenchmarkGraphSnapshots` runs five isolated commands that each remove
one of 200 source files (4 KiB each) over loopback SSH. Median batch
time on an Apple M4 across three runs of three iterations fell from
318 ms to 116 ms. Separate uploads sent 4,096,000 bytes per batch; a
fresh base sent 819,200 bytes once and unchanged bases sent no file data.
This excludes deployment, local freezing and the graph scheduler.

Workload stdout and stderr stream separately and can interleave between
tasks. A failed task blocks descendants; independent work continues.
Started tasks are never retried. The stderr summary lists task IDs and
available history IDs in declaration order. The first failure in that
order sets the exit status. Ctrl+C cancels running work and pending
dispatch, returning 130.

`nova graph --timings` shows the [history-based scheduling decision](balancing.md)
and actual durations on stderr. Item numbers refer to declaration order.
`--balance=false` keeps the original topological priority.

## Serial comparison

For a synthetic overlap check, prepend `sleep 2; ` to each consumer's
shell script above. Compare elapsed time with this single remote command:

```sh
time nova run -- sh -ec 'mkdir -p out sub; printf test > out/seed; sleep 2; cat out/seed > out/left; (cd sub && sleep 2 && cat ../out/seed > ../out/right); cat out/left out/right | tee out/result'
time nova graph
```

One run on 2026-12-16 printed `testtest` in both cases. Serial took
5.29 s; the graph took 4.07 s including output retrieval. Its two branches
ran concurrently on darwin/arm64 and linux/amd64, each queued under 1 ms,
with execution times of 2.032 and 2.004 s. This measures overlap on a
small fixture, not compiler throughput. Compare repeated runs on the same
revision, checking queue time and equivalent results before drawing
conclusions for a real workload.
