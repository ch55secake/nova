# Nova roadmap

The CLI registers builders, deploys workers and syncs local working trees to
persistent, isolated workspaces. Builds hold a workspace lock and builder slot
through sync, execution and retrieval of configured artifacts, with live
output, exit status propagation and process group cancellation. `nova history`
shows concurrent builds, phase timings, transfer sizes and results from a
local SQLite database. Editors and agents can use
[`nova run --json`](events.md) to follow the same phases, map diagnostics
to a local worktree and collect the final result.

The next step is to measure the [remote build design](architecture.md)
against real workloads.

## Acceptance workloads

1. **Nova on both builders.** Run `nova make build`
   from separate worktrees on Aegis and Rake. Check each returned binary's
   platform and execute `--version` on the matching OS.
2. **Caelum CLI.** Run `nova make cli` from Atheon with the example
   `nova.toml`. Launch `./target/debug/caelum --help` locally. Introduce an
   uncommitted compiler error, verify the streamed diagnostic and nonzero
   exit, then fix it without committing and rebuild.
3. **Concurrent sessions.** Start builds from two Caelum worktrees with
   different edits. Verify each result reflects its own files. Repeat from
   one worktree and verify overlapping builds use different workspaces.
   Confirm the next build queues when all builder slots are occupied.
4. **Native macOS package.** Run `nova make app` on Aegis. Verify the returned
   `Caelum.app` with `codesign --verify --deep --strict`, check its embedded
   revision against local HEAD and launch it on Atheon.

Compare local and remote cold builds, unchanged warm builds and single-file
edits. Record end-to-end latency alongside queue, sync, execution and retrieval
time. Measure Atheon's CPU use and memory pressure as well: a slower remote
build can still leave the laptop more responsive.

## After the MVP

Use measured workloads to guide Stardust-based scheduling and concurrency
limits. Other follow-ups include watch mode, detached jobs, separate user
accounts for shared builders, Caelum and Orbit controls, and native Nix and
BuildKit integration.
