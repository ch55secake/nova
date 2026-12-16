# Nova roadmap

The CLI registers builders, deploys workers and syncs local working trees to
persistent, isolated workspaces. Builds hold a workspace lock and builder slot
through sync, execution and retrieval of configured artifacts, with live
output, exit status propagation and process group cancellation. `nova history`
shows concurrent builds, phase timings, transfer sizes and results from a
local SQLite database. Editors and agents can use
[`nova run --json`](events.md) to follow the same phases, map diagnostics
to a local worktree and collect the final result.

See the [remote build design](architecture.md) and the
[distributed compilation experiments](distributed-compilation.md) for
when to keep a compilation on one builder.

## Acceptance workloads

1. **Nova on both builders.** Run `nova make build`
   from separate worktrees on mac-builder and linux-builder. Check each returned binary's
   platform and execute `--version` on the matching OS.
2. **Sample CLI.** Run `nova make cli` from the client with the example
   `nova.toml`. Launch `./target/debug/example --help` locally. Introduce an
   uncommitted compiler error, verify the streamed diagnostic and nonzero
   exit, then fix it without committing and rebuild.
3. **Concurrent sessions.** Start builds from two project worktrees with
   different edits. Verify each result reflects its own files. Repeat from
   one worktree and verify overlapping builds use different workspaces.
   Confirm the next build queues when all builder slots are occupied.
4. **Native macOS package.** Run `nova make app` on mac-builder. Verify the returned
   `Example.app` with `codesign --verify --deep --strict`, check its embedded
    revision against local HEAD and launch it on the client.

Compare local and remote cold builds, unchanged warm builds and single-file
edits. Record end-to-end latency alongside queue, sync, execution and retrieval
time. Measure the client's CPU use and memory pressure as well: a slower remote
build can still leave the laptop more responsive.

## After the MVP

Use measured workloads to guide resource-aware scheduling and concurrency
limits. Other follow-ups include watch mode, detached jobs, separate user
accounts for shared builders, editor integrations, and native Nix and
BuildKit integration.
