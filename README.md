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
nova status
nova doctor
```

`nova status` shows routing for this worktree, your registered builders and
active builds started on this machine. It reads local state. `nova doctor`
checks SSH and tools on the selected builder.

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

Put Nova flags before the command. Names that aren't Nova commands run on the
builder. Use `nova run -- status` to run a program named `status` there.
Nova preserves the exit status and keeps stdout and stderr separate.
Press **Ctrl+C** to stop the remote process group.

In a terminal, Nova fits tables to the available width and wraps long values.
Use `nova history show ID` for the full command. Set `NO_COLOR=1` to disable
color. Redirected output stays plain and unabridged.

Use `nova run --profile -- COMMAND` and `nova history show ID` to inspect
[tool timings and the declared critical path](docs/profiling.md).

For builds with explicit dependencies, preview a [task graph](docs/graphs.md)
offline with `nova graph --explain`, then run it with `nova graph`.
`nova check` compares a project's declared serial and parallel checks.
Use `nova affected --plan -- go test ./...` to preview
[tests affected by an edit](docs/affected.md).

[Configuration](docs/configuration.md) · [JSON events](docs/events.md) ·
[Architecture](docs/architecture.md) ·
[Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)
