# Affected tests

Use `nova affected` from the Git project root for opt-in feedback between
full checks. A normal `nova go test ./...` still runs the original suite.

```sh
nova affected --plan -- go test ./...
nova affected -- go test -race -count=1 ./...
nova affected --base origin/main -- cargo test --locked --workspace
nova affected --full -- cargo test --locked --workspace
```

The default base is `HEAD`. `--base` accepts a Git commit or ref, not a
range. Nova compares its frozen inventory to that tree, including staged,
unstaged and new non-ignored files as they appear on disk. `--plan` prints
the proposed command or the reason to run everything. It may run metadata
queries on a builder, never the test command. `--full` bypasses discovery.

The first compatible builder supplies metadata from a private copy of
the snapshot. The reduced suite runs on that builder using the same
source bytes. One test runner invocation keeps fixture setup, filters,
streams and exit status together. Nova reports the selection on stderr.

- Go: for `go test ./...` with supported discovery flags, `go list`
  identifies the packages owning changed Go files. Include their transitive
  reverse imports, including imports from internal and external tests.
- Cargo: `cargo test --locked --workspace` uses the resolved metadata graph
  to include changed workspace crates and reverse dependencies. Source
  files must be under a crate's `src`, `tests`, `examples` or `benches`.
  A single changed `tests/NAME.rs` can narrow
  `cargo test --locked -p PACKAGE --tests --no-fail-fast` to its harness.
- Both support a `nix develop -c` prefix. Arguments after the Cargo `--`
  separator stay with the native runner.

Missing or oversized metadata, unsupported arguments, unknown owners, no
changes, deletions, renames, mode or link changes, shared configuration,
manifest and lockfile edits, and commands publishing artifacts keep the
original suite. Nova never reports success just because a selection is
empty. Use full checks for undeclared dependencies such as files read at
runtime, cross-package code generation or workspace feature unification.
