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
project's toolchain installed. Use its SSH alias in place of `aegis` below.
You'll need Git and rsync on both machines and non-interactive SSH access.

```sh
brew install ch55secake/tap/nova
nova builders add aegis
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

## Examples

```sh
# Use a second builder for one command
nova builders add rake
nova -b rake uname -sm

# Let Rake take commands when Aegis is full
nova builders set aegis --fallback rake

# Pass flags through to Cargo and its test runner
nova cargo test --release -- --nocapture

# Install dependencies and build the site in the same workspace
nova run --artifact dist -- sh -c 'npm ci && npm run build'

# Run tests remotely and filter failures locally
nova go test -json ./... | jq 'select(.Action == "fail")'

# Find a build and inspect its timings and transfers
nova history -b aegis
nova history show 42

# Stream build events to an editor or agent
nova run --json -- make build
```

Put Nova flags before the command. Use `nova run --` when a program's name
clashes with a Nova command. Nova preserves the exit status and keeps stdout
and stderr separate. Press **Ctrl+C** to stop the remote process group.

[Configuration](docs/configuration.md) · [JSON events](docs/events.md) ·
[Architecture](docs/architecture.md) ·
[Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)
