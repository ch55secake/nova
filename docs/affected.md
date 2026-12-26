# Affected tests

Use `nova affected` from the Git project root for opt-in feedback between
full checks. A normal `nova go test ./...` still runs the original suite.

```sh
nova affected --plan -- go test ./...
nova affected -- go test -race -count=1 ./...
nova affected --base origin/main -- cargo test --locked --workspace
nova affected --full -- cargo test --locked --workspace
nova affected -- pytest -q tests
nova affected -- python3 -m unittest discover -s tests -p 'test_*.py'
nova affected -- jest --runInBand
```

The default base is `HEAD`. `--base` accepts a Git commit or ref, not a
range. Nova compares its frozen inventory to that tree, including staged,
unstaged and new non-ignored files as they appear on disk. `--plan` prints
the proposed command or the reason to run everything. It may run metadata
queries on a builder, never the test command. `--full` bypasses discovery.
Compare `--timings` with `--timings --full` on the same edit. The total
includes freezing, discovery, queueing, the runner and cleanup; the compact
runner summary alone excludes the cost of selection.

The first compatible builder supplies metadata from a private copy of
the snapshot. The reduced suite runs on that builder in a normal workspace.
Incremental sync compares the frozen bytes even if you keep editing during
discovery. The runner uses the usual [Rust cache policy](configuration.md#sharing-rust-dependencies),
including `--cargo-seed=false` and `--sccache=false`. One runner invocation
keeps fixture setup, filters, streams and exit status together. Nova reports
the selection on stderr.

- Go: for `go test ./...` with supported discovery flags, `go list`
  identifies the packages owning changed Go files. Include their transitive
  reverse imports, including imports from internal and external tests.
- Cargo: `cargo test --locked --workspace` uses the resolved metadata graph
  to include changed workspace crates and reverse dependencies. Source
  files must be under a crate's `src`, `tests`, `examples` or `benches`.
  A single changed `tests/NAME.rs` can narrow
  `cargo test --locked -p PACKAGE --tests --no-fail-fast` to its harness.
  Arguments after the Cargo `--` separator stay with the native runner.
- Python: for one `.py` edit, use an isolated Python 3 AST scan to follow
  reverse imports without loading project modules. Imports with the same
  component name are included conservatively. `pytest` and `python3 -m pytest`
  support conventional layouts with default discovery and no local runner
  configuration or `conftest.py`. `unittest discover -s DIR -p PATTERN`
  can narrow a conventional pattern to one test file in `DIR`. Shared
  package setup, detected dynamic imports and parse errors keep the suite.
- TypeScript: for one `.ts` or `.tsx` edit, `jest` uses its own
  `--listTests --json --findRelatedTests` resolver, then runs the discovered
  paths together. Use a `jest` executable available in the builder environment.
  Empty lists, configuration, declarations and setup edits keep the suite.

All adapters support a `nix develop -c` prefix. Tools and configuration for
the probe must be available without an existing workspace's build products.

Missing or oversized metadata, unsupported arguments, unknown owners, no
changes, deletions, renames, mode or link changes, shared configuration,
manifest and lockfile edits, and commands publishing artifacts keep the
original suite. Nova never reports success just because a selection is
empty. Use full checks for undeclared dependencies such as files read at
runtime, cross-package code generation or workspace feature unification.
