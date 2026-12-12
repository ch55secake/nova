# Nova

A distributed build engine for your personal compute fleet.

Nova's first milestone is to run an existing build command on another
machine over SSH, stream output locally, and bring the artifacts back.
The CLI currently supports `--help` and `--version`.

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
