package agent

import (
	"strings"
	"testing"
)

func TestBuildCommands(t *testing.T) {
	t.Setenv("CARGO_CRATE_NAME", "")
	t.Setenv("CARGO_PKG_NAME", "")
	for _, group := range []struct {
		want     Decision
		commands []string
	}{
		{Decision{Remote: true, Compact: true}, []string{
			"cargo +stable test -- two-words", "nix develop .#ci -c make check",
			"make -j4 build", "cargo nextest run", "nix develop -c cargo clippy --all-targets -- -D warnings",
		}},
		{Decision{Remote: true}, []string{
			"make -j4 test-race", "go -C src vet ./...", "cargo test --message-format=json",
			"cargo check --message-format json", "cargo test -- --list", "cargo test -- --nocapture",
			"cargo fmt --all -- --check", "rustup run stable rustc --emit=metadata lib.rs",
			"nix develop -c cargo test -- --format json", "go test -json ./...", "nix flake check",
			"cargo build -vv", "npm --prefix web run test:unit", "uv run python -m pytest",
			"swift test", "xcodebuild -scheme MyApp build", "cmake --build .", "ctest",
			"python3 -m unittest", "ruff format --check", "pnpm --filter web run build",
			"npx tsc --noEmit", "nix shell nixpkgs#go --command go test ./...",
			"just build-cli", "task check_all", "ninja", "golangci-lint run",
		}},
		{Decision{Remote: true, Artifact: "main"}, []string{"rustc src/main.rs", "nix develop -c rustc --edition=2024 main.rs"}},
		{Decision{}, []string{
			"rustc -vV", "rustc --print sysroot", "rustc -o /tmp/demo main.rs", "rustc -",
			"rustc -o ../unsafe main.rs", "rustc main.rs -o .git/index", "rustc --out-dir target main.rs",
			"make dev", "make cli-run", "cargo run --bin demo", "nix flake check --no-build",
			"cargo fmt", "make previews", "npm ci", "npm run test -- --watch", "uv run ruff check --fix",
			"cargo clippy --fix", "make check install", "make build watch", "make clean", "make mystery",
			"python3 -m ruff format", "python -m pytest --pdb", "npm run deploy", "npm run build:watch",
			"nix develop", "nix develop -c sh -c make", "cargo test --help", "nova make check",
			"nix develop -c nova make check", "npx eslint --fix", "go run ./cmd/server", "vitest watch",
		}},
	} {
		for _, command := range group.commands {
			if got, _ := classify(strings.Fields(command)); got != group.want {
				t.Errorf("%s: got %+v, want %+v", command, got, group.want)
			}
		}
	}
	t.Setenv("CARGO_CRATE_NAME", "demo")
	if got, _ := classify([]string{"rustc", "--crate-name", "demo", "src/lib.rs"}); got.Remote {
		t.Fatal("intercepted Cargo compiler child")
	}
}
