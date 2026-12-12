# Nova

A distributed build engine for your personal compute fleet.

Nova's first milestone is to run an existing build command on another
machine over SSH, stream output locally, and bring the artifacts back.
The CLI currently supports `--help` and `--version`.

See the [architecture](docs/architecture.md) for how remote builds will work
and the [roadmap](docs/roadmap.md) for milestones and acceptance tests.

## Run locally

With Go 1.26 installed:

```sh
make build
./bin/nova --help
```

## Contributing

Open a focused pull request against `main` and use [Conventional Commits](https://www.conventionalcommits.org/).
Run `make check` to build, test and lint locally. The first lint run downloads
the pinned version of golangci-lint. CI also scans for known Go vulnerabilities.

Use `make clean` to remove the local binary.
