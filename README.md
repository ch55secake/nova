# Nova

A distributed build engine for your personal compute fleet.

Nova's first milestone is to run an existing build command on another
machine over SSH, stream output locally, and bring the artifacts back.
The CLI currently supports `--help` and `--version`.

## Run locally

With Go 1.26 installed:

```sh
go build -o nova ./cmd/nova
./nova --help
```
