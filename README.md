# Nova

Run your usual build commands on another machine over SSH. Nova syncs your
working tree, including uncommitted changes, and streams the output back to
your terminal.

```sh
nova make build
nova cargo build --release
nova go test ./...
```

## Get started

Pick a **builder**: an Apple silicon Mac or x86-64 Linux machine with your
project's toolchain installed. Use its SSH alias in place of `mac-builder` below.
You'll need Git and rsync on both machines and non-interactive SSH access.

```sh
brew install ch55secake/tap/nova
nova builders add mac-builder
nova doctor
```

The first builder becomes the default. From your project directory, prefix
your command with `nova`. For example, in a checkout of Nova itself:

```sh
nova make build
./bin/nova --version
```

This project's [nova.toml](nova.toml) brings `bin/nova` back after a successful
build. The second command runs it locally, so choose a builder matching your
platform. Run another command from the same checkout while a build is in
progress and Nova gives it a separate workspace. The builder [sets its job
limit](docs/configuration.md#parallel-builds) from its CPUs and memory.

For automatic routing in OpenCode, Codex and Antigravity Zsh sessions, run
`nova integrate agents`. A root `nova.toml` opts in a checkout. Use
`nova routing enable` to include all linked worktrees.
[Agent setup and removal](docs/configuration.md#agent-integration).
Use `nova sessions --live` to follow active builds or `nova stats --sessions`
to compare [observed session activity](docs/configuration.md#agent-sessions).
Run `nova explain -- cargo test` to [inspect routing](docs/configuration.md#explain-routing)
without contacting a builder.

To cross-compile Rust executables for Apple Silicon or Intel Macs, see [macOS cross-compilation](docs/cross.md).

## Examples

```sh
# Pin one command to a second builder
nova builders add linux-builder --fallback mac-builder
nova -b linux-builder uname -sm

# Allow overflow both ways. Try linux-builder first for just this test run.
nova builders set mac-builder --fallback linux-builder
nova --prefer linux-builder go test ./...

# Sign in to Boat and run a build on a temporary sandbox
nova provider login boat
nova run --provision boat -- go test ./...
nova provider stop boat

# Pass flags through to Cargo and its test runner
nova cargo test --release -- --nocapture

# Install dependencies and build the site in the same workspace
nova run --artifact dist -- sh -c 'npm ci && npm run build'

# Run tests remotely and filter failures locally
nova go test -json ./... | jq 'select(.Action == "fail")'

# Find a build and inspect its timings and transfers
nova history -b mac-builder
nova history show 42

# Compare successful build timings by builder
nova stats
nova stats --project example -- make cli

# Stream build events to an editor or agent
nova run --json -- make build

# Summarize noisy builds and replay the original streams by build ID
nova --compact cargo test
nova history logs 42
```

Put Nova flags before the command. Use `nova run --` when a program's name
clashes with a Nova command. Nova preserves the exit status and keeps stdout
and stderr separate. Press **Ctrl+C** to stop the remote process group.

In a terminal, `nova history` fits the available width. Use `nova history show ID`
for the full command. Set `NO_COLOR=1` to disable color. Redirected output stays
plain and unabridged.

Use `nova run --profile -- COMMAND` and `nova history show ID` to inspect
[tool timings and the declared critical path](docs/profiling.md).

For builds with explicit dependencies, preview a [task graph](docs/graphs.md)
offline with `nova graph --explain`, then run it with `nova graph`.

## Optional Resonance export

Store the Nova Cloudflare Access
token as one password in the form `client-id:client-secret`. On macOS use
Keychain Access to create a generic password named `ingest.caelurium.dev`
with account `nova`. On Linux use Secret Service with `/usr/bin/secret-tool`:

```sh
secret-tool store --label='Nova Resonance' service ingest.caelurium.dev account nova
```

Enter the pair at the password prompt. Nova retrieves it for each nonempty
batch. Automatic export is off by default. To export future Nova builds
across all current and future Git repositories for this user, run once:

```sh
nova history export enable --global
```

This shares the lowercased primary checkout directory name as the project
alias, including for linked worktrees. Names outside the alias format use
`repo-` plus a local identifier. Repositories with the same name appear
together. Use an explicit alias to distinguish them. `status --global`
shows the default and `disable --global` removes it. Explicit per-repository
settings take precedence and survive changes to the global default.

To select just one repository or override the default, run inside it:

```sh
nova history export enable --as caelum
nova history export status
```

Use the registered alias for your project. This setting is local to your
machine and covers linked worktrees, not separate clones. Neither `nova.toml`
nor automatic routing enables telemetry. Nova queues a finished build in
the same transaction that saves its history. Queue failures roll back
independently so history can still be saved. After commit, Nova immediately
wakes an idle uploader for that repository or starts a detached one.
The uploader waits up to two seconds between builds and accepts wake-ups
for up to 45 seconds. It waits on a local pipe without polling or holding
the delivery lock. Only a new build triggers another automatic attempt
after failure. Builds do not wait for Keychain or network I/O.

`nova history export status` shows the pending count. The newest 128
queued entries per repository are retained. The next build retries failed
uploads, or use `nova history export flush` to retry and see errors now.
`nova history export disable` stops future uploads and clears pending
entries; an in-flight request may finish. Changing the alias or builder
preference also discards queued entries. Run `nova history export inherit`
to remove an override or exclusion and use the global default again.

The opted-in background uploader uses trace contract v3. It adds optional
`resonance.*` attributes to **only the first measured phase** of each build:

| Keys (without prefix) | History evidence |
| --- | --- |
| `upload_bytes`, `upload_files`, `download_bytes`, `download_files` | rsync literal bytes and transferred files, excluding Git objects and protocol traffic |
| `total_us`, `provision_us` | Build elapsed time and overflow provisioning time from pressure history; these can overlap phases |
| `cache_lookup_us`, `cache_publish_us`, `cache_read_bytes`, `cache_write_bytes` | Shared artifact cache lookup and publication durations and bytes read and written |
| `cache` | Recorded artifact cache hit flag, falling back to explicit shared `hit` or `miss`; bypass alone is unknown |
| `workspace` | `cold` or `warm` from affinity history with a recorded tool set and workspace generation |
| `termination`, `failed_phase` | `interrupted`, `cancelled` or `failed`; preparing, queued, syncing, running and retrieving map to `prepare`, `queue`, `sync`, `execute` and `retrieve` |

Unknowns and nonpositive raw measurements are omitted: history cannot
distinguish missing counters from zero. Positive durations truncate to
whole microseconds. Manual exports, `--watch` and `flush` use v1 with the
same span IDs, so replay does not enrich already accepted spans.

Only the opted-in background uploader adds `X-Resonance-Health` to an
existing trace request. Manual exports, `--watch` and `flush` send no
header. It is compact ASCII JSON (at most 512 bytes), with no identifiers
or user content:

- `v` is 1. `at_ms` is the report time and `since_ms` starts the current
  repository delivery window, both in Unix milliseconds. `errors` counts
  prior failed queued attempts, including credential failures and failed
  flushes. Nova keeps only the start time and count locally, best effort,
  and resets them on successful dequeue or a policy change that clears
  the queue.
- `depth` estimates waiting builds at selection, excluding the current
  batch. `bytes` is the exact protobuf body length. Retries have no
  exhaustion limit. Nova omits `dropped` because the uploader cannot
  reliably observe queue evictions.
- `samples` counts runs in this batch (1–32). `p95_us` is the nearest-rank
  95th percentile of the time to construct and append each run's spans,
  in whole microseconds. It excludes database access, protobuf encoding,
  credential lookup and network time.

For older builds, select the exact directory name shown in history:

```sh
nova history export --project resonance --as resonance --since 24h --watch
```

Omit `--watch` for a single batch. The exporter checks the newest 20
matching history entries (`--limit` 1–32) every 30 seconds. It sends
only finished runs with measured phases, using a five-second timeout.
It may miss runs that leave that window. Replaying a batch with the same
alias is safe: Resonance keeps the first copy of each span.

The alias, coarse command category, outcome, opaque IDs, clean Git revision and timings
go to `https://ingest.caelurium.dev/v1/traces`. Use `--include-builders`
only if the builder names are registered aliases. Commands, logs, paths
and session text stay local. Automatic exports from OpenCode hash the project
alias and session identity into Caelum's task ID at queue time. Other builds
use independent tasks. Each invocation remains a distinct build at attempt
one. History stores durations, so phase timestamps are reconstructed
consecutively from the build start, excluding unmeasured overhead.

[Configuration](docs/configuration.md) · [JSON events](docs/events.md) ·
[Architecture](docs/architecture.md) ·
[Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)
