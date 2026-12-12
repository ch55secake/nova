# Configuring Nova

## SSH and builder selection

Nova uses your OpenSSH configuration for usernames, keys, ports and jump
hosts. Check that `ssh aegis` works first. Nova runs non-interactively, so
the builder's tools must be on the PATH available to `ssh aegis 'command -v git'`.
Remote commands receive no terminal or stdin.

Register an SSH alias directly or give it a shorter name with `--host`:

```sh
nova builders add aegis
nova builders add linux --host rake --max-jobs 2
nova builders list
nova builders show linux
nova doctor -b linux
nova builders default linux
```

`nova doctor` checks the selected builder's platform, Git and rsync versions,
and reports Go and Cargo paths when available. Nova deploys its worker on
first use over SSH. The builder needs `sha256sum` or `shasum` to verify it.
Run `nova builders deploy linux` to install or verify the worker separately.

`nova builders remove linux` removes the local registration. If it was the
default, choose another with `nova builders default NAME`.

Nova stores registrations in `~/Library/Application Support/nova/config.toml`
on macOS or `$XDG_CONFIG_HOME/nova/config.toml` (normally
`~/.config/nova/config.toml`) on Linux. Use `--config PATH` for a separate file.

## Working files

Nova uses the nearest `nova.toml` or Git worktree root, falling back to the
current directory. Running from `apps/cli` runs the command in `apps/cli`
on the builder too.

For Git projects, Nova sends missing commits directly to the builder. It
syncs tracked files as they exist on disk, plus untracked files that Git
doesn't ignore. Your staging area stays local. Plain directories use file
sync alone.

By default, uploads skip `.git`, `.nova`, `.ssh`, `.DS_Store`, `.env`,
`.env.*`, `target/` and `node_modules/`. Add exclusions in `nova.toml`:

```toml
[sync]
exclude = ["*.log", "scratch/", "assets/generated/"]
```

Names match at any depth. Paths containing a slash match relative to the
project root; a trailing slash restricts a pattern to directories. These
rules filter working files, not the contents of Git history.

The worker keeps one workspace under `~/.nova/workspaces/` per client and
worktree. It removes previously synced files that disappear locally and keeps
remote-only files such as compiler caches. Builds in the same workspace queue
before syncing. Separate worktrees can run concurrently up to `--max-jobs`
(default `1`).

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
