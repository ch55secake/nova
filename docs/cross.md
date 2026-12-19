# Build Rust executables for macOS

Use `nova cross` in a Cargo project with a lockfile. The builder compiles the binary with [cargo-zigbuild](https://github.com/rust-cross/cargo-zigbuild). Nova brings one file back to the same relative path on your machine. It checks the executable bit, 64-bit Mach-O header, file type and CPU before replacing any existing file. Only use trusted builders. These checks cannot establish runtime compatibility or authenticity.

## First build

Prepare a Linux builder with Git, rsync, Rust managed by rustup, and uv on its non-interactive SSH PATH. Register its SSH alias with `nova builders add linux-builder`. From a checkout that defines a binary named hello, run

```sh
nova cross -b linux-builder --bin hello --setup --release
file target/aarch64-apple-darwin/release/hello
```

With a configured [temporary provider](configuration.md#temporary-builders) and the same prerequisites on its image, replace `-b linux-builder` with `--provision boat`. Provider usage may incur charges.

`--setup` explicitly allows downloads on the builder. It runs `rustup target add` for the selected toolchain and uses uv to run with cargo-zigbuild 0.25.1 and ziglang 0.14.1. Repeat the flag to reuse uv's cache. Without it, install Cargo, the target standard library, cargo-zigbuild and Zig on the builder beforehand. Alternatively use `--nix` with a project providing all four through `nix develop`. Nix and setup are mutually exclusive.

## Targets and paths

The default is Apple Silicon. To build for Intel from a workspace and select a package, use

```sh
nova cross --bin hello -p tools --target x86_64-apple-darwin --setup
file target/x86_64-apple-darwin/debug/hello
```

`--platform` selects the builder OS and architecture independently of the Rust target. Cargo runs with `--locked --target-dir target` in the current project subdirectory. Output is `target/<target>/<debug-or-release>/<bin>` under that directory. On memory-constrained builders, use `--jobs 1` to compile one crate at a time. This limits Cargo concurrency within a single Nova job. Use `--json` for Nova's normal event stream. To invoke the unrelated Rust cross tool directly, use `nova run -- cross build`.

For a project with native framework dependencies, provide the path to an SDK you are authorized to use on the builder and set the deployment target. These flags set `SDKROOT` and `MACOSX_DEPLOYMENT_TARGET` for Cargo. Nova does not copy an SDK from your Mac.

```sh
nova cross --bin desktop --macos-min 13.0 --sdk-root /opt/MacOSX.sdk --release
```

## Local packaging

For a project with an existing packaging or signing script, pass its absolute path on the command line. The executable runs locally in the invocation directory with the absolute path of the downloaded binary as its only argument. Nova passes the argument directly without a shell. Only select a trusted executable outside the output tree. No project configuration can opt you into local execution.

```sh
nova cross --bin hello --setup --release --package-with "$HOME/bin/sign-hello"
```

For example, the following macOS script ad-hoc signs a standalone development executable.

```sh
#!/bin/sh
set -eu
/usr/bin/codesign --force --sign - --timestamp=none "$1"
/usr/bin/codesign --verify --strict "$1"
```

The local step runs only after a successful build, retrieval and provider handling. If it fails, the downloaded file remains and Nova reports failure. Keep signing credentials on the Mac.

## Limits

This command builds a single Rust executable. It does not adapt an arbitrary Makefile, package a GUI automatically or supply an Apple SDK. Native dependencies, framework links, build scripts and resources can require additional tools or a macOS builder. Use the project's own bundle and signing procedures for distribution. Test the result on its target Mac.
