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
[Conflux](https://github.com/ch55secake/conflux) selects the next patch,
builds the embedded workers, and uses GoReleaser to package Nova. The release
job publishes a draft after checking its uploaded files against the saved
manifest. To choose a higher version on an untagged commit, run Release on
`main` and enter the version without `v`. Local builds report `nova dev`.

Run `conflux plan` from this checkout to compare the latest release with
Homebrew, or `conflux verify --tag v1.0.30` to check the downloaded files
for a specific version. Both commands use `gh` and are read-only.

Pull requests that change the release workflow, scripts or `conflux.toml`
rehearse packaging without publishing. If publication fails, rerun the
failed job in the original run to reuse its verified archives and tag.

After publication, the workflow triggers the [Homebrew tap](https://github.com/ch55secake/homebrew-tap)
to update the formula. Nova's `HOMEBREW_TAP_TOKEN` Actions secret needs
Actions write access to the tap repository only. If dispatch fails, rerun
only the failed job to avoid publishing another release.
