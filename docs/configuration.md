# Configuring Nova

## Automatic routing in Git worktrees

Run `nova routing enable` once anywhere in a checkout to opt this user into
automatic routing across existing and future linked worktrees, including
detached checkouts. This is a preference for integrations: it does not install
shell hooks or change explicit `nova run` commands.

```sh
nova routing status              # effective decision and source
nova routing disable --worktree  # keep just this checkout local
nova routing enable --worktree   # remove that override
nova routing disable             # revoke the shared repository opt-in
```

Integrations can use `nova routing status --quiet` from the command's working
directory. It succeeds only when routing is enabled. A worktree opt-out wins
over a root `nova.toml`, which wins over repository opt-in. Otherwise routing
is disabled. Revoking the shared preference leaves `nova.toml` effective.

Nova stores user preferences under `~/.nova/routing/`, keyed by the canonical
Git common directory for the repository and the private Git directory for a
worktree override. Nested repositories and separate clones are independent.
Moving the repository may require a new opt-in. Only the routing decision is
shared: a checkout without `nova.toml` uses Nova's default sync rules and no
configured artifacts. It does not inherit another branch's exclusions,
requirements, cache settings or output paths.

## Agent integration

With a builder registered, run these commands from a trusted repository:

```sh
nova integrate agents    # install for this user
nova integrate status
nova routing status      # current worktree
nova routing enable      # optional: opt in all linked worktrees
```

Nova adds one source line to `${ZDOTDIR:-$HOME}/.zshenv`. New non-interactive
Zsh command shells with `OPENCODE_SESSION_ID`, `CODEX_THREAD_ID` or
`ANTIGRAVITY_CONVERSATION_ID` use Nova shims in opted-in worktrees.
Interactive shells keep normal tool lookup.
The hook follows `cd`; inherited shims check the command's working directory
again. Rerun `nova integrate agents` after moving or upgrading the executable.
`nova integrate remove` removes the hook and shims, leaving routing preferences
and builders intact. It does not change agent instruction files.

The shims recognize build, check, lint and test commands for Make, Cargo,
Go, Swift, JavaScript, Python and other common tools. For example, Nova
forwards `nix develop -c cargo +stable test` as one command. Ordinary Cargo
and common Make checks use compact output; structured output, test discovery
and verbose flags request full streams. Simple standalone `rustc` binaries
and relative `-o` outputs are retrieved relative to the invoking directory.
Use artifact rules for other layouts.

Editing, interactive, preview, watch and unrecognized actions run locally.
Use `nova run -- COMMAND ...` explicitly for custom scripts, absolute tool
paths, shells that replace PATH, or when piping full output. A remote failure
is never retried locally. Only opt in projects whose build scripts you trust.

For managed dotfiles, use `nova integrate agents --dir /absolute/dedicated/dir`
and source `/absolute/dedicated/dir/init.zsh` from `.zshenv`. Pass the same
`--dir` to `status` or `remove`. Nova refuses to rewrite a symlinked startup
file. When migrating, remove old build wrappers, PATH hooks and tool symlinks
from the previous integration first. Keep SSH and provider policy separate.

## Builder storage

Set limits by registered builder name in the user's `policy.toml`:

```toml
[storage.mac-builder]
max_workspace_gib = 100
min_free_gib = 25
```

Both limits are optional whole GiB; zero disables a limit. Set the same
policy on each client using the account. Limits cover reusable Nova workspaces
from **all clients** on that account. The free-space check uses the filesystem
containing `~/.nova`. The workspace budget counts allocated blocks in synced
trees, including outputs. Shared sccache, toolchains and artifact caches are
outside the budget and are never evicted.

```sh
nova storage -b mac-builder          # usage, free space and replica locks
nova gc -b mac-builder               # preview policy cleanup
nova gc -b mac-builder --apply       # enforce policy now
nova gc -b mac-builder --all         # preview all idle workspaces
```

Add `--apply` to `--all` to discard every idle replica. Eviction removes the
remote source copy and generated files, oldest sync first. The next build
resyncs from the local checkout. A busy replica stays protected through
retrieval. Previews estimate recovery; shared blocks or snapshots can reduce
actual savings.

Workers check free space at admission and scan the budget about every five
minutes on demand. Under pressure they evict idle workspaces immediately.
The budget is a soft target: active builds can grow beyond it. If free space
is still too low the worker declines the build before sync, allowing the
usual fallback. If even clearing all workspaces cannot meet the free-space
floor, Nova declines without flushing them. No background service is needed.

## Explain routing

```sh
nova explain -- nix develop -c make check
nova explain -- cargo fmt
nova explain --run -- ./scripts/verify.sh
nova explain --prefer linux-builder --requires go -- go test ./...
nova explain --provision sandbox -- make build
```

By default `explain` simulates a command reaching the agent shims in the
current directory, even from an interactive terminal. It shows the worktree
preference, matching rule, output mode and artifact selection. It does not
check whether a particular shell actually loaded the integration. Use
`nova integrate status` to inspect the installation.

`--run` or a run override before `--` (such as `-b`, `--prefer`, `--compact`
or `--artifact`) models an explicit `nova run`, bypassing automatic command
classification and inferred outputs. Put tool arguments after `--`.

Only the primary and its direct fallback are candidates. A pin or artifact
retrieval prevents fallback. Last-seen platforms come from local history;
they may have changed. Nova cannot verify current capabilities, connectivity
or slots offline. It reads configuration and Git paths without scanning
sources, recording a build, probing SSH, running commands or invoking hooks.
It omits workload arguments, cache probe scripts and provider command arrays.

## SSH and builder selection

Nova uses your OpenSSH configuration for usernames, keys, ports and jump
hosts. Check that `ssh mac-builder` works first. Nova runs non-interactively, so
the builder's tools must be on the PATH available to `ssh mac-builder 'command -v git'`.
Remote commands receive no terminal or stdin.

Register an SSH alias directly or give it a shorter name with `--host`:

```sh
nova builders add mac-builder
nova builders add linux-builder --host build-server --max-jobs 2
nova builders list
nova builders show linux-builder
nova doctor -b linux-builder
nova builders default linux-builder
```

`nova doctor` checks the selected builder's platform, Git and rsync versions,
and reports Go and Cargo paths when available. Nova deploys its worker on
first use over SSH. The builder needs `sha256sum` or `shasum` to verify it.
Run `nova builders deploy linux-builder` to install or verify the worker separately.

`nova builders remove linux-builder` removes the local registration. If another
builder uses it as a fallback, clear that setting first. If it was the
default, choose another with `nova builders default NAME`.

Nova stores registrations in `~/Library/Application Support/nova/config.toml`
on macOS or `$XDG_CONFIG_HOME/nova/config.toml` (normally
`~/.config/nova/config.toml`) on Linux. Use `--config PATH` for a separate file.

Optional user policy lives in `policy.toml` in the **default** Nova config
directory, even with `--config`. Set `excluded_hosts = ["private"]` to reject
that builder name or SSH alias, including `private.example.org`. Matching is
case-insensitive by full name or first DNS label, before SSH alias resolution.
The default exclusion list is empty. Builder edits never rewrite policy.

### Multiple routes to one builder

In `policy.toml` list alternate SSH aliases by primary **SSH host**, not display
name. All routes for a host must reach the same machine and account:

```toml
[routes]
mac-builder = ["mac-vpn", "mac-via-jump"]
```

Nova gives the first route a 250 ms head start, adding another platform probe
after each failure or 250 ms wait. Only the winning route receives the worker,
Git and rsync transfers and command. A pin or artifact rule pins the machine,
not the network path. Configure authentication and host verification in OpenSSH.
`nova builders show NAME` lists alternate routes; `nova builders deploy NAME`
shows which SSH host responded. No VPN software is required by Nova.

### Workload requirements

Use `nova run --requires cmake --requires ninja -- make build` or specify
requirements for every command in the project's `nova.toml`:

```toml
[requirements]
platform = "linux/amd64"
tools = ["cmake", "ninja"]
```

`--platform` must agree with a declared platform. Extra tools are additive.
Tool names refer to the SSH session's PATH, before entering any build shell.
If the primary cannot be reached or lacks a declared capability, an unpinned
command without artifact retrieval can use its configured direct fallback.
Nova never retries a workload after dispatch.

### Temporary builders

For one-off infrastructure, define a provider in the user's `policy.toml`:

```toml
[providers.sandbox]
create = ["/opt/build-tools/lease", "create", "--image", "dev"]
destroy = ["/opt/build-tools/lease", "destroy"]
```

```sh
nova run --provision sandbox -- go test ./...
```

Both commands run locally from the user's home directory as exact argument
arrays with the same unique `nova-…` lease ID appended. `create` must wait
until SSH, Git, rsync and the toolchain are ready, then print one SSH alias
on stdout. Send progress to stderr. Nova applies the normal host exclusions,
project requirements and artifact rules. No persistent registration is needed.

`destroy` must be idempotent: Nova calls it after retrieval, on cancellation
and even after failed creation. Creation has a ten-minute timeout and cleanup
has an independent two-minute timeout. Use a provider-side expiry to reclaim
leases after a client crash. Cleanup errors include the lease ID and preserve
an earlier workload failure. By default only `--provision` starts a lease.
Automatic overflow requires a separate user policy and a reusable provider.

### Reusable builders

To share one machine per local user and provider across commands and
worktrees, add these settings to the provider above:

```toml
idle_timeout = "2h"
check = ["/opt/build-tools/lease", "check"]
renew = ["/opt/build-tools/lease", "renew"]
```

Use `nova providers status sandbox` to inspect it and `nova providers stop
sandbox` to remove it early. Stop refuses while a build is active. Stop before
changing providers or accounts. Only share machines across trusted projects:
source and caches remain on the machine, and idle time may be billed.

Nova appends the lease ID to all four hooks. `create` and `renew` must set a
server-side lifetime of `NOVA_LEASE_TTL_SECONDS` seconds (whole seconds,
minimum one minute). Nova renews during long builds and after the last user
finishes, including on failure or cancellation. An automatic overflow
candidate starts renewing only after it passes tool checks and reserves
a slot. No local daemon is required.
`check` returns 0 for a usable machine, 3 only for confirmed expiry, and any
other nonzero status for an error. Only confirmed expiry allows replacement.
Nova runs `destroy` to clean up expired or incomplete leases before replacing
them. Session metadata lives under `~/.nova/providers/NAME/`.

### Queue overflow

To measure demand without calling any provider hooks, add this to the user's
`policy.toml` alongside a warm provider. Change `observe_only` to `false`
to permit automatic VM starts and source transfers to that provider.

```toml
[autoscaling]
enabled = true
observe_only = true
provider = "sandbox"
platform = "linux/amd64"
min_queued = 2
pressure_duration = "15s"
max_wait = "45s"
max_instances = 1
max_starts_per_day = 5
```

Only ordinary runs (including agent builds) participate. Explicit builder
pins, artifact retrieval, explicit provisioning and conflicting platform
requirements bypass overflow. Set `[autoscaling]` with `enabled = false`
in a project's `nova.toml` to veto automatic cloud use. Project settings
cannot enable it. Use only for projects trusted to share a cloud builder.

Nova waits for a busy reservation and tries the direct fallback first. If
neither can take the job, a warm VM can compete immediately. A cold start
requires two eligible jobs waiting on the same builder pair for 15 seconds,
or one waiting 45 seconds, with the example limits. Connectivity failure
alone is not queue pressure. The time limits start at confirmed contention,
not at CLI launch. No background process runs between builds.

Two computers can meet that threshold together. For example, one eligible
job from each computer waiting on the same builder account can trigger
Boat after 15 seconds instead of each waiting 45 seconds. The clients must
use the same builder names (either preference order), provider, platform,
`min_queued`, `pressure_duration` and observation mode. Only one submitting
host acts on split demand. Cancelling a job or winning a slot removes its
ticket. If shared demand can't be confirmed, local thresholds still apply.

When at least three successful execution times for this exact command,
checkout and directory and three provider provisioning times are known,
Nova compares the medians of up to nine recent samples each. Jobs shorter
than a cold start defer that trigger until `max_wait`. This is a heuristic,
not a prediction of when another builder will finish.

For repeated bursts, `nova run --predictive -- make check` can bring
forward a cold start. To apply this to all ordinary runs, set
`predictive = true` in the user's `[autoscaling]` policy. This requires
enabled autoscaling and respects `observe_only`, the project veto, daily
budget and short-job rule. The default records forecasts without changing
the start thresholds. A warm lease still competes immediately.

An early predictive start needs `min_queued` local waiters for at least one
second. Nova rechecks demand under the provider lock. It requires three successful
cold starts for the provider platform and three successful runs on **each**
route for the same command, checkout, directory and builder pair in the past
14 days. It uses up to nine samples per group. The VM must beat both the
permanent queue and time to result by more than a second after elapsed
waiting. The comparison favors permanent capacity: lower-quartile waits
and finishes versus upper-quartile startup plus the slowest observed VM
sync and execution combined. Sparse history keeps the normal thresholds.

Concurrent clients using the same local account share one VM, including
explicit leases. The only supported `max_instances` is 1 per local pool.
Sharing a queue does not share provider credentials, leases or daily budgets.
The automatic attempt budget is per provider in local history, resets at
UTC midnight, and includes failed and cancelled creates. It does not cap
manual starts, VM hours or charges. Keep history intact to retain the count.
The permanent reservations stay live during provisioning. The first ready
slot wins; only the winner receives the file inventory. Provider failures
leave the permanent queue intact. Execution failures are never retried.

```sh
nova explain -- cargo test          # eligibility and thresholds, offline
nova providers status               # inspect the configured overflow lease
nova stats --autoscaling --since 24h
```

Stats count local waiting builds, not unique bursts. The shared pressure
count shows how often another host helped meet the threshold. Observe-only
counts show threshold crossings per build, not billable starts. Overflow wins count
dispatches, including failed workloads. Use `nova history -b ephemeral:sandbox`
for build results; it includes explicitly provisioned jobs too.
When forecasts exist, stats compare projected and actual time to result
on the selected route for successful jobs, from contention for permanent
builders or from the start request for cold VMs. Warm wins are excluded
from that comparison. Predictive wins count reservations, not time saved.

### Would another builder shorten this batch?

With autoscaling configured, `nova graph --timings` and `nova shard
--timings` also replay the chosen schedule with one hypothetical VM slot.
This is **observe only**, even if ordinary runs may start VMs. These
commands still execute the batch on permanent builders. Neither the
prediction nor `graph --explain` calls a provider, reserves a lease, spends
the daily budget or enters the live pressure queue.

```sh
nova graph --timings
nova graph --timings --capacity-start 30s   # assume a 30-second startup
```

Read the stderr report alongside the normal estimated and actual schedule
times. `ready` and `blocked` describe the initial graph. An eligible wait
starts only after all predecessors finish and ends when a permanent slot
takes the task. Free slots are an estimate from compatible lane limits and
other active sessions on this client. The replay uses historical total
times including contention; it doesn't guess when those sessions finish.

- Compare the permanent schedule, a request at batch start and a request
  delayed by `min_queued`, `pressure_duration`, the short-job rule and
  `max_wait` applied to simulated waits. These waits aren't live worker
  offers. A serial chain creates no pressure, however long it runs.
- Use the median of three to nine successful cold reservations in the
  last 14 days, or supply `--capacity-start` for a hypothetical scenario.
  Missing task estimates, disabled balancing or insufficient startup
  history leave the existing pressure policy in control. Builder pins,
  project vetoes and exhausted daily budgets preclude the comparison.
- The extra slot uses the first compatible permanent builder on the
  provider platform as a speed proxy, assuming the same tools. It only
  takes work when permanent slots are occupied. Artifact producers,
  consumers and groups that must stay together remain on permanent hosts.
  Median total already includes transfers; reported transfer is the
  median sync plus retrieval interval per assigned item. Add the observed
  maximum minus median execution time per item as a cold-cache allowance.
  This spread can include unrelated slowdowns. Idle is unused slot time
  from VM readiness to batch completion, excluding any lease tail.
- `starts today` counts real automatic attempts across this provider.
  Predictive starts and their actual idle cost are zero. A positive
  potential saving is a hypothesis. Require repeated measured gains over
  ordinary pressure-based overflow, including lease idle time, before
  allowing predictions to trigger provisioning.

Example replay: eight identical one-second `sleep` shards on two Linux
slots, with a 15-second pressure threshold and 45-second maximum wait.
The first run took 4.789 s and supplied history. The next predicted
4.763 s and measured 4.799 s. With a hypothetical one-second startup the
extra slot took two items, idled 189 ms and projected 3.572 s. On the
third run a 30-second startup projected no saving (4.694 s permanent,
4.765 s measured). Neither batch reached the pressure threshold. These
measurements check permanent timing accuracy, not VM performance.

### Boat

Boat is built in. Run `nova provider login boat` and approve Nova in your
browser. No Boat CLI, OAuth app registration or configuration edits are
required. Login alone does not start a sandbox or enable autoscaling.

```sh
nova provider login boat
nova run --provision boat -- go test ./...
nova provider status boat
nova provider stop boat
nova provider logout boat
```

Login opens a browser and listens on a temporary loopback port. Grant
`sandbox.read`, `sandbox.create`, `sandbox.update`, `sandbox.delete-own`,
`exec` and `network.write`. Nova stores the grant in macOS Keychain or
Linux Secret Service and rotates tokens under the provider lock. If login
is required again, background builds keep waiting on permanent builders.
With an active lease, Nova checks that the new login can read the same
sandbox and its lease label before saving the grant. For an interrupted
creation, Nova checks the label and any usable part of the saved ID.
If verification fails, Nova keeps the current credentials and provider.
Stop the lease before switching accounts or revoking access. Provisioning
can incur charges; automatic overflow still requires the autoscaling policy
above with `provider = "boat"`.

Nova passes a per-lease configuration to OpenSSH, Git and rsync. It pins
the host key through the authenticated API and uses api.ipify.org to
restrict inbound access to your public IPv4 address. The default idle
timeout is two hours. Override `idle_timeout` under `[providers.boat]`
in user policy if needed.

`warm` means SSH, Git and rsync are available. For a direct `nix` command
or a declared Nix tool, Nova also checks Nix before offering the Linux
VM. If missing, it verifies the pinned x86_64 Linux release and installs
it once per VM in single-user mode (using `sudo` only to create `/nix`).
Flakes and `nix-command` are enabled for that request. Shell wrappers
can declare `--requires nix`. The first download and cold flake
dependencies can take time. A setup failure leaves permanent reservations
live; `nova history show ID` reports the failed admission stage.

If you already use the [Python adapter](../contrib/providers/boat.py),
successful login switches `boat` to the native provider, preserving the
configured idle timeout and autoscaling settings. Nova records the choice
under `~/.nova/providers/boat/` without rewriting managed policy. Logout
does not silently switch back to the old CLI account.

## Parallel builds

Run multiple `nova` commands from separate terminals or agents, even in
the same checkout. They share the builder account's slots. When all slots
are busy, the next command waits before syncing. Ctrl+C cancels a queued
command too.

When several machines submit jobs to the same builder account, they take
turns. A burst from ten sessions on one computer gets one turn before the
other computer's next eligible job. Each turn goes to that machine's oldest
request that can use a slot and a workspace replica. Running builds finish
normally. Each builder orders its own queue, so a job can still run sooner
on a free fallback. A blocked request keeps its place. Cancelling or winning
on another builder withdraws it automatically.

This works automatically with updated clients on each computer. Sessions
and worktrees with the same hostname share a turn. Queues that include an
older ticket without a host identifier use arrival order until it leaves.

New builders use `auto`. The worker budgets four CPUs and 6 GiB of RAM per
build, based on a clean desktop compilation. It takes the smaller whole
number of jobs that fit, with a minimum of one. For example, a 10-CPU,
16 GiB builder normally runs two builds; a 24-CPU, 64 GiB builder runs six.
This limits simultaneous commands, not the compiler threads inside them.

Automatic limits can borrow one extra slot on a primary builder when
budgeting the normal slots leaves at least two CPUs and 2 GiB of RAM.
The latest five completed runs of the same command, checkout, directory
and primary replica within seven days must all have succeeded in at most
two seconds of process time, averaging at most one core (10 ms tolerance),
with OS peak RSS at most 256 MiB and no observed pressure. Missing usage
or changed tool or replica identity disables the hint. The surplus job
needs replica zero and cannot refill ahead of a waiting full-size automatic
request. No borrowing for fixed limits, artifacts, provider or fallback jobs.

The worker rechecks capacity while waiting. macOS memory pressure or less
than 6 GiB available on Linux reduces the limit to one until memory recovers.
Running jobs finish normally. Linux also accounts for Go's CPU quota and
affinity detection and cgroup v2 memory limits.

```sh
nova builders show mac-builder                 # local setting
nova builders deploy mac-builder               # current limit and builder resources
nova builders set mac-builder --max-jobs 1     # fixed limit for future commands
nova builders set mac-builder --max-jobs auto  # restore automatic sizing
```

Existing numeric `max_jobs` settings, including the previous default of `1`,
stay fixed. Use `--max-jobs auto` to remove the override. Use the same setting
on clients sharing a builder account; each invocation applies its own limit
to the shared slots.

### Overflow to a second builder

With both SSH aliases registered, set each builder as the other's fallback:

```sh
nova builders set mac-builder --fallback linux-builder
nova builders set linux-builder --fallback mac-builder
```

Nova tries the default builder first. Use `--prefer` to choose which builder
to try first for one command, without changing the default for other sessions.

```sh
nova --prefer linux-builder go test ./...    # linux-builder first, then mac-builder if linux-builder is full
nova --prefer mac-builder cargo test      # mac-builder first, then linux-builder if mac-builder is full
nova -b linux-builder uname -sm              # linux-builder only, even when busy
```

When a request queues on the preferred builder, Nova immediately
requests a slot on its fallback too. If both are busy, the first to reserve
a slot wins. Nova releases the other reservation before sending files.
Each command runs once, with at most two builders in the queue. A reciprocal
fallback never sends a request back to the first builder. `nova history`
shows where the command ran. An immediately available fallback can briefly
wait for a [warm primary](#workspace-affinity).

Use `-b` instead of `--prefer` for commands that depend on a particular OS.
Commands that retrieve artifacts stay on the original builder so a Linux
executable cannot replace a macOS binary. `--no-artifacts` allows overflow
again.

Choose a fallback with the tools and dependencies your commands require.
If the fallback is unreachable or lacks the requested executable on its
PATH, Nova keeps waiting for the primary. It does not inspect nested commands
or retry failed builds.

```sh
nova builders set mac-builder --fallback=''    # disable only mac-builder → linux-builder
```

### SSH reuse

For registered builders Nova asks OpenSSH to reuse authenticated connections
for worker, Git and rsync sessions, including subsequent runs within 30
seconds of idle time. The control socket is private to your account, route
alias and OpenSSH connection identity under `~/.nova/ssh`. No SSH config
edits are required. Set `NOVA_SSH_MULTIPLEX=0` to use your SSH settings
instead. Nova also uses the existing settings for provider leases and when
the socket directory is unavailable, too long or not private.

### Workspace affinity

For an ordinary command, the primary still starts immediately when available.
When it reports busy and its direct fallback reserves immediately, Nova
compares the remaining costs before sending either builder any files:

- Estimate sync plus execution on each builder and add historical queue
  time only to the busy primary. The fallback already has a slot. Use
  medians of up to nine matching successes per candidate in the last day,
  requiring at least three each. Confirmed artifact cache hits are excluded:
  restoring a file does not measure the cost of running the command.
- Match the checkout, workspace, revision, relative directory, arguments,
  platform and builder. Workers report an opaque replica generation and a
  digest of executable metadata for the command and required PATH tools.
  No extra SSH connection or version command is needed. List important
  compilers in `requirements.tools`; tools hidden inside a wrapper and
  changes to uncommitted inputs may invalidate estimates.
- When exact evidence is sparse, use five to nine matching observations
  from the same Git repository over seven days, including other revisions
  and linked worktrees. Match command, directory, builder, platform, tool
  digest and cold/existing state. Discard evicted generations from this
  checkout. These estimates need a saving of at least one second and 10%
  of fallback cost, and cap waiting at 500 ms. They never select reusable
  files or change cache keys.
- Require an existing primary generation with matching non-cold samples.
  An empty fallback uses prior cold samples when available, otherwise
  comparable past timings. Without sufficient evidence, take the available
  slot. Temporary provider leases, disposable workspaces, shards and graphs
  do not participate in this comparison.
- Wait only when the primary's estimated work saves at least 500 ms and
  its median queue fits within half those savings, capped at **2 seconds**.
  The fallback keeps its reservation during that grace period. If the
  primary times out, fails or reserves a different replica, use the fallback.
  Both workers keep their usual exclusive locks; only one runs the command.

`nova explain --run -- COMMAND` gives a read-only estimate using the last
observed identities. At runtime the worker confirms its current identity.
`nova history show ID` separates the estimate and wait budget from actual
wait, builder, workspace state and measured phases. An existing workspace
is a hint, not proof that a compiler reused output.

To compare routing with a controlled release, run
`nova go test -race -v ./internal/remote -run 'TestExecution/first_available_builder/workspace_affinity'`.
The loopback fixture seeds a Go dependency on one builder, makes it busy,
then releases it when the other builder reserves. It injects a wait budget
to isolate the reservation behavior from history collection. One run took
159 ms and one duplicate compile with first-available routing versus 107 ms
and zero duplicate compiles with the warm reservation. A timeout or eviction
still required one compile. These are illustrative timings, not a guaranteed
speedup or a prediction for a particular project.

## Working files

Nova uses the nearest `nova.toml` or Git worktree root, falling back to the
current directory. Running from `apps/cli` runs the command in `apps/cli`
on the builder too.

For Git projects, Nova sends missing commits directly to the builder. It
syncs tracked files as they exist on disk, plus untracked files that Git
doesn't ignore. The builder gets a separate Git index reflecting staged
changes. For checks that use `git ls-files`, stage new files with `git add`
before running Nova; no commit is required. Untracked files remain untracked.
If you edit a staged file again, the command reads the latest working copy
while `git show :path` reads the staged version. Plain directories use file sync alone.

By default, uploads skip `.git`, `.nova`, `.ssh`, `.DS_Store`, `.env`,
`.env.*`, `target/` and `node_modules/`. Add exclusions in `nova.toml`:

```toml
[sync]
exclude = ["*.log", "scratch/", "assets/generated/"]
```

Names match at any depth. Paths containing a slash match relative to the
project root; a trailing slash restricts a pattern to directories. These
rules filter working files and staged uploads, not the contents of Git history.

The worker prefers the primary workspace under `~/.nova/workspaces/` for
each client and worktree. Overlapping builds use other persistent copies,
each with its own Git index, source files and build directory. The worker
removes previously synced files that disappear locally and keeps remote-only
files such as compiler caches. A new copy starts cold by default. Run
dependent steps in a single command if they need to share generated files.

For a warm workspace, Nova compares small regular files with the builder
over the existing SSH connection. Matching files skip rsync. The comparison
reads both copies, so it catches changes made by a previous build and
local edits that preserve size and timestamp. See
[incremental source sync](architecture.md#incremental-source-sync) for limits.

## Sharing Rust dependencies

At a Git project root with `Cargo.toml` and `Cargo.lock`, Nova automatically
requests private dependency seeding and the builder's `sccache` wrapper
for ordinary `cargo build`, `check`, `test` and `clippy` runs, and single
Make targets `build`, `check`, `test`, `lint` and `cli`. The same applies
behind `nix develop -c`. Custom target, profile, config and manifest flags
on Cargo commands disable inference. Graph tasks declare caches separately.
`nova history show ID` reports an installed seed and wrapper configuration;
configuring a wrapper is not proof of a compiler cache hit.

Automatic wrapper selection defers to existing Cargo config files.
Install `sccache` on the builder's SSH path (`nova doctor` checks for it).
Request it explicitly with `nova --sccache cargo build` or in `nova.toml`:

```toml
[cache]
sccache = true
```

Use `nova --sccache=false cargo build` to bypass the project setting.
Missing `sccache` and existing `RUSTC_WRAPPER` or `CARGO_BUILD_RUSTC_WRAPPER`
environment settings leave the command environment alone. The wrapper
environment takes precedence over Cargo configuration files.

Each replica keeps its own `target/`. Cacheable Rust compilations use
the builder user's `~/.nova/sccache` and `~/.nova/sccache.sock` by default.
Existing sccache server and directory settings take precedence. Inspect hits
with `nova -b mac-builder --sccache sccache --show-stats`. Cache keys and eviction
are managed by sccache; incremental workspace crates still use Cargo's local
outputs. Two cold builds can both miss before either stores a result.

### Seeding a new Cargo target

Run `nova --cargo-seed cargo build --locked` in one worktree, then in a
linked worktree on the same builder. Or enable it for the project, including
Make and Nix commands, by adding `cargo_seed` to the existing cache settings:

```toml
[cache]
sccache = true
cargo_seed = true
```

Seeding is independent of `sccache`. Set either project key to `false`
to disable automatic selection. The command-line flags override project
settings. Seeding needs a Git
worktree root with `Cargo.toml` and `Cargo.lock`. When `target/` is absent,
Nova tries the most recent compatible idle workspace from the same client
and repository. Both runs must participate. The working directory, command
executable and required tools, sccache setting, Cargo manifests, lockfile,
root Cargo config, Rust toolchain files and Nix flake inputs must match.

Nova uses macOS `clonefile` or Linux `FICLONE` to give the new workspace
private copies of dependency libraries, their fingerprints and finalized
rustc incremental data under `target/debug/`. Cargo still runs and checks
the cache. Local crate fingerprints, final binaries, build script outputs
and symlinks stay behind. A busy donor, unsupported filesystem or failed
clone means a normal cold build.

`nova explain -- cargo build --locked` shows the request. A successful
clone prints `nova: seeded Cargo cache using copy-on-write` on stderr.
Use `--cargo-seed=false` to opt out for a run; it leaves an existing
`target/` intact. Compare fresh worktrees when measuring the effect.

## Build artifacts

Add a rule to `nova.toml` to copy specific outputs back to the same paths
under your local project root. For example, to retrieve a Rust binary:

```toml
[[artifacts]]
command = ["cargo", "build", "--release"]
paths = ["target/release/myapp"]
```

The full command and arguments must match exactly. `nova cargo build` won't
match this rule. Upload exclusions such as `target/` don't affect retrieval.
With no matching rule, outputs stay on the builder.

```sh
# Replace the configured paths for this run
nova run --artifact dist --artifact reports/summary.txt -- make build

# Leave all outputs on the builder
nova run --no-artifacts -- make build
```

Paths are relative to the project root even when running from a subdirectory.
Use literal file or directory names. Nova skips retrieval on command failure
and reports a failed build if a requested output is missing or transfer fails.
Downloads are staged before installation. Files replace their local counterparts;
directories merge without deleting unrelated local files. Executable bits and
relative symlinks inside bundles are preserved. Requested paths cannot traverse
symlinks, use `..` or address Git metadata.

Nova serializes retrieval into the same local project. If two builds return
the same file, the last installation wins. Use separate worktrees or distinct
output paths to keep both results.

If you request one regular file between 8 MiB and 1 GiB inclusive, Nova
automatically reuses matching chunks from the installed file, even if an
insertion moved them. The builder compresses and sends only missing chunks
over the running build's SSH connection. Nova verifies every chunk with
SHA-256 before installation. A missing or unreadable local file just needs
a full download. Other sizes, directories and lists of outputs use rsync.
No extra tools, configuration or persistent chunk cache are needed.

## Agent sessions

```sh
nova status                           # routing, builders and active builds
nova status -b mac-builder            # snapshot for one registered builder
nova sessions                         # recent activity by session and worktree
nova sessions --live                   # active builds, refreshed every second
nova stats --sessions --project app    # aggregate outcomes and timings
nova history show 42                   # session fingerprint for a build
nova sessions --since 2h
nova stats --sessions --since 2026-12-16
nova history --since 2026-12-16T09:00:00Z
```

`nova status` reads local settings and active builds across worktrees, without
contacting builders. Outside a Git worktree it still shows builders and active
builds. Use `nova doctor` for a live SSH and tool check.

Nova groups observations by a short hash of the OpenCode session or Codex
thread ID, independent of the checkout. The original identifier is not saved.
Builds without an agent fingerprint are grouped by origin:

- `legacy`: no attribution record. This includes older builds and some
  v1.0.19 commands that didn't record a session.
- `manual`: terminal input with no recognized agent ID or `CI` marker.
  This is a terminal heuristic; scripts can also inherit a terminal.
- `unknown`: an attribution record exists, but the caller is unidentified.

`sessions`, `stats` (including `--sessions`) and `history` accept `--since`.
It includes starts at or after the cutoff, before applying `-n`. Use a
positive duration relative to invocation (`30m`, `24h`), a date at local
midnight, or an RFC3339 timestamp with a time zone. Idle sessions and
commands that bypass Nova are invisible.

`sessions` keeps the latest remote build and local decision per session and
worktree, plus concurrent builds in the selected window. `--live` shows
only active builds and prints a single snapshot when redirected. Live phase
times are estimates. Readers do not modify the history database. A dead
client appears as `interrupted`, not active.

Agent shims record `local` for a local tool decision and `skipped` for a
build observed outside an opted-in worktree. These are routing decisions,
not successful executions. Only the tool name, worktree, timestamp, decision
and session fingerprint are recorded for local routes. No shell history,
prompts, local arguments or output are collected.

Both views default to 100 matching observations. Use `-n` to change the
window. Builder and exact-command filters exclude local decisions. Session
statistics use successful builds for median queue and execution times.
Artifact cache hits count only measured `--artifact-cache` and `--shared-cache` lookups, never
inferred compiler cache hits or fast builds.

## Local build history

```sh
nova history                            # 20 most recent builds, newest first
nova history --project nova -b mac-builder -n 5
nova history show 42                    # use an ID from the list
nova stats                              # latest 100 matching builds
nova stats --project example -b mac-builder -- make cli
```

`--project` matches the project root's directory name. `--builder` matches
the registered name, even if you've since removed the builder. Use `show`
to see the full worktree path, relative working directory, Git revision and
dirty state, builder platform, command, result and retrieved artifacts.

`nova stats` matches the exact argument list after `--`, if supplied. Filters
apply before `-n` limits the results across all builders. Each builder's
summary counts all statuses. Only successful builds contribute to the median
and nearest-rank 95th percentile (P95); retrieval includes only runs that
retrieved artifacts. With fewer than 20 samples, P95 is the maximum.

For six or more successes with the same worktree, directory, command, platform
and artifact paths, Nova compares median total time in the older and newer
halves, skipping the middle build for odd counts. This describes observed
times, including queueing. History doesn't distinguish cold and warm caches
or record toolchain versions.

Queue time measures the wait for the workspace and builder slot, including
connecting to a fallback if it wins. Execution time measures the command
on the builder. Sync and retrieval are timed on
the client. Total time also includes scanning, SSH setup and worker deployment.
Upload and download count regular files and new file data before compression,
excluding reused blocks, chunk indexes, Git objects and SSH overhead. Artifact
sizes include reused files, so a warm build can return a binary with zero bytes
downloaded.

For a completed build that queued or tried another builder,
`nova history show ID` lists each candidate's last offer. For a busy
candidate it also shows the initial reason for waiting, slots in use,
job limit, number of earlier requests and how many other submitting hosts
were queued. The arrival count isn't a prediction of how many turns you'll
wait. `busy` as the last offer means the client never saw a later reservation
or rejection from that worker.
`Builder` identifies where the command ran.

A failed retrieval can follow a successful command. Check the failure phase
alongside the command exit code. Ctrl+C marks a build `cancelled`. If the
connection drops during execution or the client disappears, the build is
marked `interrupted`. After a client crash, timings reflect the last recorded
phase transition.

Nova keeps history in `~/.nova/history.db` on the client. It stores the
command arguments, but no environment variables or command output.

## Compact output

```sh
nova --compact cargo test --workspace
nova run --compact -- make check
nova history logs 42 >stdout.log 2>stderr.log
```

`--compact` captures the command's two streams locally. When the build ends,
Nova shows a bounded selection of warnings, errors, test summaries and
surrounding lines, plus the last lines of other output. It drops routine
Cargo progress and passing test lines. Nova prints timings and a replay
command to stderr. The command's exit status is preserved.

`nova history logs ID` replays the original bytes to stdout and stderr
separately, stdout first. The latest 20 completed compact builds keep
private, unabridged files under `~/.nova/logs/`. Normal builds stream
directly without saving logs. `--compact` and `--json` are mutually exclusive.

## Build benchmarks

Specify how the workload selects a fresh output directory and how to identify
its toolchain. For example:

```sh
nova bench --edit cmd/nova/main.go --target-env GOCACHE --toolchain 'go version' -- go build ./cmd/nova
nova bench --edit src/main.rs --target-env CARGO_TARGET_DIR --toolchain 'rustc -Vv; cargo -V' -- cargo build
```

Each of three rounds uses an empty directory for `--target-env`, repeats the command
unchanged, then appends one newline to the builder's copy of the specified file
and repeats once more. Nova restores the file and drops the temporary directory.
One reservation and sync cover all rounds. No artifacts are installed and Nova
doesn't inject sccache. Cold means empty build outputs, not empty system caches.
Use a command that respects `--target-env` (e.g. `GOCACHE` for Go) and set
`--toolchain 'go version'` to probe the same environment as the command.

The report on stderr shows process medians and min–max ranges alongside session
timings. History stores samples by build ID. A median increase of at least 10%
against the preceding matching session is flagged only when both sessions have
at least three rounds (`--count`). Matching requires the same checkout, directory,
command, builder, platform, toolchain probe and result, edit path and target variable.

## Experimental file cache

```sh
nova run --artifact-cache 'go version' --artifact bin/tool -- go build -o bin/tool ./cmd/tool
```

Use only for deterministic commands with one regular output outside the source
inventory. A hit skips the command entirely, including side effects and output
streams. The shell probe must identify the actual toolchain and any external
inputs such as build environment settings. The builder hashes synced files,
modes, symlink text, Git revision and staged state, platform, probe and output,
working directory, sccache setting, arguments and artifact path. It doesn't
follow links to external inputs or fingerprint unsynced state.

Successful outputs are copied into `~/.nova/artifacts-v1` (private to the SSH
user, shared across replicas). Nova verifies SHA-256 over permissions and bytes
before restoring a copy. Missing or corrupt blobs trigger a build. If saving
the cache entry fails, Nova reports the error and still retrieves the output.
There is no automatic eviction; remove that directory on the idle builder to
reclaim space.

## Shared deterministic results

Use `nova run --shared-cache --artifact bin/tool -- make tool` for an
explicitly trusted, deterministic **single-file** build. A hit skips the
whole invocation, including stdout, stderr and side effects. Don't use this
for tests, signing, publishing, or builds that depend on time or workspace
paths. For compiler reuse within a changing build, prefer sccache with its
own remote backend or a native tool cache. Those understand individual
compilations, but can't safely substitute the final result of an arbitrary
command. Nova uses a mounted filesystem rather than adding a cache service.

Configure one action in the user's `policy.toml`:

```toml
[shared_cache]
project = "/absolute/canonical/checkout"
dir = "."
command = ["make", "tool"]
output = "bin/tool"
trusted_hosts = ["builder-a", "builder-b"]
trusted_providers = ["sandbox"] # optional, for explicit --provision
path = "/mnt/private-results"
namespace = "tools"
identity = "/opt/build-tools/tool-identity"
max_entry_mib = 64
max_mib = 1024
```

Provision `/mnt/private-results/nova-v1-tools` (mode `0700`) on the shared
mount. Use a single trusted account and a filesystem supporting cross-host
`flock` and atomic rename. Mount credentials belong to the operating system.
Everyone with write access, including jobs running under that account, can
supply executable results. Separate trust domains with different accounts
and mount permissions; checksums detect corruption, not hostile writers.
`trusted_hosts` matches the actual SSH alias after route selection. A trusted
provider authorizes only the alias returned by its lease hook. Projects and
alternate `--config` files cannot declare trust.

The worker runs the absolute identity executable with no arguments in the
command's working directory and environment. It must print one JSON object
with five nonempty strings, for example:

```json
{"toolchain":"compiler-and-sdk-digest","target":"linux-amd64-v2","flags":"effective-flags-digest","environment":"relevant-settings-digest","dependencies":"resolved-inputs-digest"}
```

Compute these from actual inputs, including implicit flags, wrappers, CPU
features and external dependencies. Exit nonzero when any input is unknown.
Nova cannot detect a false declaration. Probe output is private and capped
at 16 KiB and five seconds. The key also covers worker platform, exact
argv, directory, output, Git revision and index, sccache setting and synced
file names, modes and bytes. Missing identity, symlink inputs, an output in
the inventory, profiling or unmatched policy bypass reuse. `--artifact-cache`
and `--shared-cache` are mutually exclusive.

Authorized requests use a fresh disposable workspace. The worker verifies
SHA-256 over the action key, mode and bytes of a staged copy before atomic
installation. Missing, unavailable, oversized or corrupt entries are misses.
Only successful results are published. A busy writer skips publication;
the next writer removes interrupted staging files and evicts oldest entries
to fit the namespace byte limit and 1,024-entry cap. Each lookup and publish
transfers at most `max_entry_mib` of payload. Filesystem timeout behavior
depends on mount settings.

`nova history show ID` and the JSON result's `shared_cache` show hit, miss
or bypass, lookup and publish times, publication success and payload bytes
separately from source sync and client retrieval. Lookup includes the probe
and hashing. Bypasses don't count as cache misses.

### Loopback measurement

Run `nova go test -race -v ./internal/remote -run 'TestExecution/first_available_builder/shared_results'`.
Two native workers with separate home directories compile a generated Go
package using `go tool compile` and share only the result store. One run
on macOS arm64 measured the following from reservation through retrieval:

| Invocation | Wall | Lookup | Publish | Shared payload |
| --- | ---: | ---: | ---: | ---: |
| First uncached compile | 742 ms | — | — | — |
| Warm uncached compile | 80 ms | — | — | — |
| Populate on first worker | 1,625 ms | 1,546 ms | 1.4 ms | 2,295,520 B written |
| Fresh second worker | 37 ms | 9.6 ms | — | 2,295,520 B read |
| Warm first worker | 38 ms | 9.1 ms | — | 2,295,520 B read |

These are local filesystem timings, not a network speedup estimate. The
first lookup cost more than the compile. Measure probe startup, mount
latency and reuse frequency before opting in.

## Incremental transfer experiment

### Artifact downloads

Two Caelum desktop debug builds (134,684,304 and 134,725,648 bytes) on
macOS arm64 over SSH, with openrsync protocol 29. Median retrieval times
from three interleaved runs per case, with matching SHA-256 outputs:

| Local starting point | Nova 1.0.44 | Chunked | New file data, chunked |
| --- | ---: | ---: | ---: |
| Missing | 3.922 s | 1.978 s | 134,725,648 B |
| Previous build | 4.064 s | 1.489 s | 112,305,981 B |
| Ten bytes changed | 4.271 s | 0.241 s | 10,832 B |
| Identical | 0.330 s | 0.264 s | 0 B |

To isolate retrieval, put two binaries in `prev/` and `next/` in a scratch
project. Before each run, reset local `target/bin` to the previous binary
or remove it for a first download. For the small edit and identical cases
use the previous binary on both sides, changing ten local bytes at offset
62,500,123 for the edit. Compare `timings_ns.retrieval` on the same builder:

```sh
nova run --json --artifact target/bin -- sh -ec 'mkdir -p target
cp -p next/binary target/bin'
cmp target/bin next/binary
```

The previous build forced a full download with `--link-dest`. On a separate
loopback run, the receiver got 134.7 MB with that method, 58.8 MB with rsync
compression level 1, 109.9 MB with a private copy of the old binary as the
delta basis, 43.6 MB combining both and 46.7 MB with chunking. The smallest
transfer used more CPU: 2.62 CPU-seconds for both ends versus 1.44 for
chunking. Plain rsync used 0.45 CPU-seconds and won on loopback (0.49 s
versus 0.82 s). The SSH results depend on available bandwidth and CPU.

### Source uploads

```sh
nova go test ./internal/remote -run '^$' -bench '^BenchmarkIncremental$' -benchtime=5x -count=3
```

One byte changes in a 32 MiB deterministic file. Both paths use Nova's rsync
options over a local SSH stand-in. The alternative retains a 64 KiB block
inventory, hashes all blocks, rsyncs changed blocks and reassembles the file.
Timing includes chunking and reconstruction, excludes seeding and final equality
checks. Literal bytes exclude protocol overhead. On mac-builder (M4, openrsync),
median of three five-edit averages:

| Method | Literal bytes/edit | Time/edit |
| --- | ---: | ---: |
| Normal rsync | 5,800 | 230.4 ms |
| Fixed blocks + rsync | 700 | 62.6 ms |

The second delta is smaller because rsync also matches data inside a changed
block. These are loopback measurements with an intact warm receiver, not WAN
estimates. Source uploads still use normal rsync.

## Independent test shards

```sh
nova shard --shard ./internal/history --shard ./internal/worker -- go test '{}'
```

Each `--shard` replaces every standalone `{}` argument with one literal value.
The executable must be on PATH. Nova checks it and any `--requires TOOL` on the
default builder and direct fallback. `--platform linux/amd64` restricts eligible
hosts; `-b NAME` pins every shard. Available lanes follow automatic capacity or
the configured limit, with final admission controlled by the normal slot locks.

The shards share a source inventory and stream stdout and stderr separately.
Output can interleave. Each started shard gets its own history entry; artifacts
are disabled. A failure doesn't stop other shards. The stderr summary includes
all shards in input order, even queued cancellations. The first failure in that
order sets the exit status; interruption returns 130.

Shards and graphs [balance work using recent timings](balancing.md).
Use `--timings` for the scheduling decision and measured results on stderr,
or `--balance=false` to run the original next-available-lane strategy.

### Discover test groups

```sh
nova shard --discover --plan -- go test ./...
nova shard --discover --timings -- go test -run '^TestAPI' ./internal/...
nova shard --discover -- cargo test --locked -p my-cli --tests --no-fail-fast
```

Use `--discover` only when packages or test executables can run independently.
Keep suites sharing a database, port or serial setup across executables in
one ordinary `nova run`. Nova cannot infer those constraints from a test name.
`--plan` contacts the builders and runs metadata commands but no tests. It
lists group IDs, proposed order, eligible builders and available estimates.
The same IDs link results to build numbers on stderr. Native runners report
individual cases and own setup, filtering, skips and teardown.

* **Go:** `go list` expands one `./...` or `./path/...` pattern. Each package
  runs once, including its `TestMain`. The adapter accepts `-run`, `-skip`,
  `-count`, `-timeout`, `-short`, `-race` and `-v`.
* **Cargo:** use the flag order shown above. `cargo metadata --no-deps`
  identifies library, binary and integration harnesses in one package.
  `--no-fail-fast` lets other harnesses finish on failure. Pass filters after
  `--`, including `--ignored`, `--include-ignored`, `--exact` and `--skip`.
  Each builder runs one Cargo group at a time to favor reuse of its target
  directory. Cargo handles compilation and configured target runners. Nova
  never copies native binaries between builders.

Discovery uses one snapshot and compares ordered inventories on builders
matching the first eligible OS and architecture. Use equivalent toolchains
and runner configuration. Unsupported flags (including serial execution),
failed discovery, different inventories, metadata over 8 MiB or fewer than
two or more than 1,024 groups keep the original invocation. No retry occurs
after tests start. With only one compatible builder Nova normally skips the
probe and lets the runner parallelize locally. `--plan` still shows candidate
groups; `--balance=false` exercises the split for comparison.

#### End-to-end comparison

Warm macOS arm64 runs, timed from CLI launch to exit including builder
selection, queueing, discovery, sync and compilation where applicable:

| Workload | Ordinary | Forced split | Default discovery | Matching case outcomes |
| --- | ---: | ---: | ---: | ---: |
| Nova `go test -count=1 -v ./internal/...` | 9.74 s | 17.31 s | 8.31 s | 118 |
| Caelum `c350bf24`, Cargo example above with `-p caelum-cli` | 1.50 s | 4.19 s | 1.35 s | 8 |

These are single observations under varying load. Both had only one
compatible builder: nine Go packages or two Cargo harnesses cost more to
dispatch separately than to run together. Default discovery ran the original
command; timing differences from ordinary runs reflect noise. This experiment
doesn't establish a multi-builder speedup. The adapter fixtures also compare
deliberate failures and ignored cases against native exit codes 1 and 101.

## Task graphs

Use [a task graph](graphs.md) when jobs depend on one another or need to
exchange files. `nova graph` reads `nova.graph.toml` at the project root or
an explicit `--plan FILE`. Ordinary commands do not load a graph.

## Find a regression

```sh
nova bisect --good v1.0.8 --bad HEAD -- go test -count=1 ./internal/worker
```

Use a test with a single transition from passing to failing along the first-parent
chain. Nova verifies both endpoints, then binary-searches the range. It repeats
the same argument vector in the same relative directory at least twice per
revision (`--attempts`). The first reservation selects the builder for the
entire search. Every attempt uses a fresh detached local worktree and disposable
remote workspace. Current edits and generated outputs are excluded. Toolchain
and user-level caches still belong to the builder; pin dependencies in the test.

Exit 0 means good. The expected failure defaults to 1; use `--bad-exit 101` for
Cargo, or wrap the command to distinguish the target failure from other errors.
Mixed results, unexpected statuses, infrastructure errors and mismatched
endpoints stop the search as inconclusive. The report on stderr includes the
resolved revisions, command, build IDs and outcomes. A completed search exits 0.
