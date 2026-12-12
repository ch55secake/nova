# Contributing to Nova

With Go 1.26 and Make installed, build the CLI and bundled workers:

```sh
make build
./bin/nova --help
make check
```

`make check` builds, tests and lints Nova. Tests use Git and rsync. The first
lint run downloads the pinned version of golangci-lint. `make clean` removes
the local binaries.

Use [Conventional Commits](https://www.conventionalcommits.org/) and open a
focused pull request against `main`.

## Releases

Each push to `main` publishes a [GitHub release](https://github.com/ch55secake/nova/releases)
with macOS and Linux archives for amd64 and arm64, plus `checksums.txt`.
The workflow increments the patch version automatically. To choose a higher
version, run the Release workflow on `main` and enter the version without `v`.
Local builds report `nova dev`.

After publication, the workflow triggers the [Homebrew tap](https://github.com/ch55secake/homebrew-tap)
to update the formula. Nova's `HOMEBREW_TAP_TOKEN` Actions secret needs
Actions write access to the tap repository only. If dispatch fails, rerun
only the failed job to avoid publishing another release.
