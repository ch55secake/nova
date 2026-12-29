// Package agent implements Nova's optional PATH integration for coding agents.
package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var tools = strings.Fields(`make gmake just task ninja nix spock go golangci-lint staticcheck
	cargo rustup rustc swift xcodebuild cmake ctest npm npx pnpm yarn bun bunx
	tsc eslint jest vitest next vite python python3 uv poetry pytest ruff mypy`)

type Decision struct {
	Remote   bool
	Compact  bool
	Artifact string
}

// Only include recognized tool names and fixed reasons in the explanation.
// Never echo arbitrary command arguments, assignments or script contents.
type matchResult struct {
	Decision
	rule string
}

func classify(argv []string) (Decision, string) {
	var d matchResult
	if len(argv) == 0 || !slices.Contains(tools, argv[0]) {
		return Decision{}, "no agent shim for this executable"
	}
	if !d.match(argv) {
		if slices.Contains(tools, d.rule) {
			d.rule += ": no matching build action"
		}
		return Decision{}, d.rule
	}
	d.Remote = true
	for _, arg := range argv[1:] {
		if oneOf(arg, "-json --list --nocapture --no-capture --verbose -v -vv -vvv") ||
			strings.HasPrefix(arg, "--show-output") || strings.HasPrefix(arg, "--json") ||
			strings.HasPrefix(arg, "--message-format") || strings.HasPrefix(arg, "--format") ||
			strings.HasPrefix(arg, "--output-format") || strings.HasPrefix(arg, "--reporter") {
			d.Compact = false
		}
	}
	return d.Decision, d.rule + " rule"
}

func oneOf(s, words string) bool {
	for word := range strings.FieldsSeq(words) {
		if word == s {
			return true
		}
	}
	return false
}

func task(name string) bool {
	build := false
	for _, word := range strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("-.:_", r) }) {
		if oneOf(word, "dev run watch serve preview previews install deploy publish fix write update format fmt") {
			return false
		}
		build = build || oneOf(word, "build compile check test tests lint vet verify validate typecheck bench coverage ci")
	}
	return build
}

func localOption(tool, arg string) bool {
	flag, _, _ := strings.Cut(arg, "=")
	if tool == "jest" && oneOf(arg, "--watch=false --watchAll=false") {
		return false
	}
	if oneOf(flag, "-h --help --version --dry-run --fix --write --watch --watchAll --open --interactive --edit --update-snapshots --updateSnapshot") {
		return true
	}
	switch tool {
	case "make", "gmake", "just", "task", "ninja":
		return flag == "-v" && tool != "ninja" || flag == "-l" && oneOf(tool, "just task") ||
			oneOf(flag, "-n --list --summary --show -V -p -q --question --print-data-base --list-all --dump -t")
	case "ctest":
		return flag == "-N"
	case "tsc", "eslint", "npm", "yarn", "pnpm", "bun":
		return flag == "-v" || tool == "tsc" && flag == "-w"
	case "vitest", "jest":
		return oneOf(flag, "watch dev --ui -u --update")
	case "pytest":
		return oneOf(flag, "-V --pdb --trace")
	case "nix":
		return flag == "--no-build"
	case "cargo", "ruff":
		return flag == "-V"
	}
	return false
}

// Skip global options only when locating the action. Never rewrite the argv
// passed to the builder, including toolchains and nested command separators.
func actionArgs(tool string, args []string) []string {
	for len(args) > 0 {
		arg := args[0]
		switch {
		case arg == "--":
			return args[1:]
		case arg == "-j" || arg == "--jobs":
			if len(args) > 1 {
				if _, err := strconv.Atoi(args[1]); err == nil {
					args = args[1:]
				}
			}
		case oneOf(tool, "make gmake") && oneOf(arg, "-l --load-average --max-load"), tool == "ninja" && arg == "-l":
			if len(args) == 1 {
				return nil
			}
			if _, err := strconv.ParseFloat(args[1], 64); err == nil {
				args = args[1:]
			}
		case oneOf(arg, "-C --directory -f --file --justfile --config --color --manifest-path --workspace --prefix -F --filter --cwd --project --package-path --with --python --group --package") ||
			arg == "-w" && oneOf(tool, "npm yarn just"):
			if len(args) == 1 {
				return args
			}
			args = args[1:]
		case strings.HasPrefix(arg, "-"), strings.HasPrefix(arg, "+"), strings.Contains(arg, "="):
		default:
			return args
		}
		args = args[1:]
	}
	return args
}

func (d *matchResult) match(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	tool, args := argv[0], argv[1:]
	if !slices.Contains(tools, tool) {
		d.rule = "unrecognized nested command"
		return false
	}
	d.rule = tool
	for _, arg := range args {
		if arg == "--" && oneOf(tool, "go cargo") {
			break
		}
		if localOption(tool, arg) {
			flag, _, _ := strings.Cut(arg, "=")
			d.rule = tool + " local-only option " + flag
			return false
		}
	}
	switch tool {
	case "rustc":
		if !d.rustc(args) {
			d.rule = "rustc query, compiler child or unsupported input/output"
			return false
		}
		return true
	case "cmake":
		return len(args) > 0 && args[0] == "--build"
	case "python", "python3":
		for len(args) > 0 && oneOf(args[0], "-B -I -O -OO -S -u") {
			args = args[1:]
		}
		if len(args) == 0 {
			return false
		}
		if args[0] == "-m" && len(args) > 1 {
			return oneOf(args[1], "unittest build") || oneOf(args[1], "pytest mypy ruff") && d.match(args[1:])
		}
		name := filepath.Base(args[0])
		return filepath.IsLocal(args[0]) && strings.HasSuffix(name, ".py") &&
			(strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test.py"))
	case "pytest", "mypy", "staticcheck", "ctest", "tsc", "eslint", "jest", "vitest":
		return true
	case "xcodebuild":
		return slices.ContainsFunc(args, func(s string) bool { return oneOf(s, "build test analyze build-for-testing test-without-building") })
	}

	args = actionArgs(tool, args)
	if len(args) == 0 {
		return oneOf(tool, "make gmake ninja just task")
	}
	action, rest := args[0], args[1:]
	// Show only fixed action names, never custom targets or option values.
	if oneOf(action, "all app build check cli lint test tests vet bench clippy nextest fmt format dev previews watch run install ci") {
		d.rule = tool + " " + action
	}
	switch tool {
	case "make", "gmake", "ninja", "just", "task":
		d.Compact = oneOf(tool, "make gmake") && oneOf(action, "app build check cli lint test")
		build := false
		for _, goal := range args {
			if strings.HasPrefix(goal, "-") || strings.Contains(goal, "=") || goal == "clean" {
				continue
			}
			if !oneOf(goal, "all app cli docs workers specs structure") && !task(goal) {
				d.rule = tool + ": local-only or unrecognized target"
				return false
			}
			build = true
		}
		return build
	case "nix":
		switch action {
		case "build":
			return true
		case "flake":
			return len(rest) > 0 && rest[0] == "check"
		case "develop", "shell":
			for i, arg := range rest {
				if arg == "-c" || arg == "--command" {
					return d.match(rest[i+1:])
				}
			}
		}
	case "go":
		return oneOf(action, "build test vet") ||
			action == "tool" && len(rest) > 0 && oneOf(rest[0], "vet staticcheck golangci-lint") ||
			action == "run" && len(rest) > 1 && strings.SplitN(filepath.Base(rest[0]), "@", 2)[0] == "golangci-lint" && rest[1] == "run"
	case "cargo":
		if action == "fmt" && !slices.Contains(rest, "--check") {
			d.rule = "cargo fmt edits files; use --check for a read-only check"
			return false
		}
		d.Compact = oneOf(action, "b build c check t test clippy") || action == "nextest" && len(rest) > 0 && rest[0] == "run"
		return d.Compact || oneOf(action, "bench doc rustc rustdoc audit deny llvm-cov tarpaulin fmt")
	case "rustup":
		return action == "run" && len(rest) > 1 && d.match(rest[1:])
	case "swift", "spock":
		return oneOf(action, "build test")
	case "next", "vite":
		return action == "build"
	case "npm", "pnpm", "yarn", "bun":
		switch action {
		case "ci":
			return false
		case "exec", "x":
			return d.match(actionArgs(tool, rest))
		case "workspace":
			return len(rest) > 1 && d.match(append([]string{tool}, rest[1:]...))
		case "run", "run-script":
			return len(rest) > 0 && task(rest[0])
		case "tsc", "eslint", "jest", "vitest", "next", "vite":
			return d.match(args)
		}
		return task(action)
	case "npx", "bunx":
		return d.match(args)
	case "uv", "poetry":
		return action == "build" || action == "run" && d.match(actionArgs(tool, rest))
	case "ruff":
		return action == "check" || action == "format" && slices.Contains(rest, "--check")
	case "golangci-lint":
		return action == "run"
	}
	return false
}

func (d *Decision) rustc(args []string) bool {
	if os.Getenv("CARGO_CRATE_NAME") != "" || os.Getenv("CARGO_PKG_NAME") != "" {
		return false
	}
	var source, output string
	simple := true
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		flag, _, _ := strings.Cut(arg, "=")
		switch {
		case oneOf(flag, "- -V -vV --print --explain --out-dir"), filepath.IsAbs(arg):
			return false
		case arg == "-o", arg == "--edition":
			if len(args) == 0 {
				return false
			}
			if arg == "-o" {
				output = args[0]
			}
			args = args[1:]
		case strings.HasPrefix(arg, "-o"):
			output = arg[2:]
		case strings.HasPrefix(arg, "+"), flag == "--edition", oneOf(arg, "--test -O -g"):
		case strings.HasSuffix(arg, ".rs"):
			source = arg
		default:
			simple = false
		}
	}
	if !filepath.IsLocal(source) {
		return false
	}
	if output == "" && simple {
		output = strings.TrimSuffix(filepath.Base(source), ".rs")
	}
	if output != "" && output != "-" {
		if !filepath.IsLocal(output) || strings.Contains("/"+output+"/", "/../") || filepath.Clean(output) == "." ||
			strings.Contains("/"+strings.ToLower(output)+"/", "/.git/") {
			return false
		}
		d.Artifact = output
	}
	return true
}
