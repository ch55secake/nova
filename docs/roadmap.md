# Nova roadmap

The CLI supports local builder registration, default selection and SSH
diagnostics. Aegis has been probed; live verification on Rake is pending.
The remaining milestones implement the [remote build design](architecture.md)
in order. Each milestone has an observable completion criterion.

| Milestone | Done when |
| --- | --- |
| Builder configuration | Register, inspect, test and select Aegis and Rake using existing SSH aliases. Verify platform and tool availability in non-interactive sessions. |
| Worker deployment | Install the correct worker on both platforms, reuse it on the second run and upgrade without disrupting a running invocation. |
| Execution | Preserve arguments, relative working directory, separate output streams and exit status. Ctrl+C and SSH disconnects leave no running compiler or stuck reservation. |
| Workspace sync | Build unpublished commits and uncommitted changes, including renames and deletions. Reuse warm caches and isolate linked Git worktrees. |
| Artifact retrieval | Return only the requested files or directories after success. Report missing outputs and reject destinations outside the project. |
| Local history | Query SQLite records for simultaneous runs, including phase timings, transfer sizes and failed or interrupted builds. |
| Agent integration | Consume NDJSON from a subprocess, associate diagnostics with the right local worktree and observe a final build result. |

Capture phase events and timings as execution is implemented so history and
agent output use the same measurements.

## Acceptance workloads

1. **Nova on both builders.** Run `nova run --artifact bin/nova -- make build`
   from separate worktrees on Aegis and Rake. Check each returned binary's
   platform and execute `--version` on the matching OS.
2. **Caelum CLI.** Run `nova make cli` from Atheon with the example
   `nova.toml`. Launch `./target/debug/caelum --help` locally. Introduce an
   uncommitted compiler error, verify the streamed diagnostic and nonzero
   exit, then fix it without committing and rebuild.
3. **Concurrent sessions.** Start builds from two Caelum worktrees with
   different edits. Verify each result reflects its own files. Repeat from
   one worktree and verify the second sync waits for the first retrieval.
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
