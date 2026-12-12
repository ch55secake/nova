# Nova

A distributed build engine for your personal compute fleet.

Nova syncs your working tree to a persistent workspace, runs non-interactive
commands over SSH and streams stdout, stderr and the exit status back to your
terminal. Build outputs stay on the builder until artifact retrieval lands.

See the [architecture](docs/architecture.md) for how remote builds will work
and the [roadmap](docs/roadmap.md) for milestones and acceptance tests.

## Install

```sh
brew install ch55secake/tap/nova
```

## Run locally

With Go 1.26 installed:

```sh
make build
./bin/nova --help
```

## Register a builder

Use the same aliases you use with `ssh`. Registration is local and the first
builder becomes the default. `--host` lets the Nova name differ from the SSH
alias. Set usernames, keys, ports and jump hosts in your SSH config.

```sh
nova builders add aegis
nova builders add rake --host rake --max-jobs 1
nova builders list
nova builders show rake
nova doctor
nova doctor -b rake
nova builders default rake
nova builders test aegis
```

`doctor` and `builders test` use non-interactive SSH. Connect with `ssh`
first to establish host trust. The checks report the OS, architecture,
Git and rsync versions, and the paths to Go and Cargo if installed.
`nova builders remove NAME` only removes local settings. Removing the
default clears it without redirecting future work to another machine.

Settings live in `~/Library/Application Support/nova/config.toml` on macOS
or `$XDG_CONFIG_HOME/nova/config.toml` (normally `~/.config/nova/config.toml`)
on Linux. Pass `--config PATH` to use a separate file.

## Run a remote build

```sh
nova make build
nova ./bin/nova --version
nova -b rake git --version
nova run -- sh -c 'printf "started\n"; sleep 2; printf "done\n"'
```

Nova uses the default builder unless you specify `-b NAME`. Put Nova flags
before the executable. Everything after it belongs to the remote program,
including `--help` and `--`. Use `nova run --` for names that collide with
Nova commands. Arguments go directly to the program; invoke a shell explicitly
for remote pipelines or redirects.

The command gets no interactive terminal or stdin. Ctrl+C cancels the remote
process group and exits with status 130. Losing the SSH session also cancels
the workload.

## What gets synced

Run from a project directory with Git, rsync and OpenSSH installed locally.
Nova finds the nearest `nova.toml` or Git worktree root, falling back to the
current directory. Running from `apps/cli` runs the command in `apps/cli` on
the builder too.

For Git projects, Nova sends missing commits directly to a private ref on
the builder and sets a detached HEAD at the local revision. It syncs tracked
files as they exist on disk, plus untracked files that Git doesn't ignore.
Your staging area stays local. A plain directory uses file sync alone.

By default, uploads skip `.git`, `.nova`, `.ssh`, `.DS_Store`, `.env`,
`.env.*`, `target/` and `node_modules/`. Add exclusions in `nova.toml`:

```toml
[sync]
exclude = ["*.log", "scratch/", "assets/generated/"]
```

Names match at any depth. Paths containing a slash match relative to the
project root; a trailing slash restricts a pattern to directories. These rules
filter working files, not the contents of Git history.

The worker keeps one workspace under `~/.nova/workspaces/` per client and
worktree. It removes previously synced files that disappear locally, preserving
remote-only files such as compiler caches. Builds in the same workspace queue
before syncing. Separate worktrees can run concurrently up to `--max-jobs`
(default `1`).

## Deploy a worker

Nova deploys the worker automatically before running a command. To install or
verify it separately:

```sh
nova builders deploy aegis
nova builders deploy rake
```

`make build` and release builds bundle workers for macOS arm64 and Linux
amd64. Deployment checks the remote platform and uploads the matching binary
over SSH only when needed. The builder needs `sha256sum` or `shasum`, but
doesn't need Go. Nova verifies the checksum before installing under
`~/.nova/workers/<sha256>/nova-worker` and checks the worker's protocol and
platform. A standalone deployment exits after the handshake. Older versions stay available
for clients that still use them.

## Releases

Each push to `main` publishes a [GitHub release](https://github.com/ch55secake/nova/releases)
with macOS and Linux archives for amd64 and arm64, plus `checksums.txt`.
Versions start at `v1.0.0` and increment the patch number automatically.
To choose a higher version, run the Release workflow manually on `main` and
enter the version without `v`. Run `nova --version` to check the installed
version. Local builds report `nova dev`.

After publication, the release workflow triggers the [Homebrew tap](https://github.com/ch55secake/homebrew-tap)
to update the formula. Set Nova's `HOMEBREW_TAP_TOKEN` Actions secret to a
fine-grained token with Actions write access to the tap repository only.
If dispatch fails, rerun only the failed job to avoid publishing another release.

## Contributing

Open a focused pull request against `main` and use [Conventional Commits](https://www.conventionalcommits.org/).
Run `make check` to build, test and lint locally. The first lint run downloads
the pinned version of golangci-lint. CI also scans for known Go vulnerabilities.

Use `make clean` to remove the local binary.
