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
nova ./bin/nova --version
```

**Build outputs stay on the builder.** The second command runs the binary
from the first build. Each Git worktree gets its own persistent workspace,
so repeated builds reuse compiler caches.

## Examples

```sh
# Use a second builder for one command
nova builders add rake
nova -b rake uname -sm

# Pass flags through to Cargo and its test runner
nova cargo test --release -- --nocapture

# Install dependencies and build in the same remote workspace
nova npm ci
nova run -- npm run build

# Run tests remotely and filter failures locally
nova go test -json ./... | jq 'select(.Action == "fail")'
```

Put Nova flags before the command. Use `nova run --` when a program's name
clashes with a Nova command. Nova preserves the exit status and keeps stdout
and stderr separate. Press **Ctrl+C** to stop the remote process group.

[Builders and sync](docs/configuration.md) · [Architecture](docs/architecture.md) ·
[Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)
