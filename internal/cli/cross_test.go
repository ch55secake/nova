package cli

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/remote"
)

func TestCrossPlan(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nova.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "nested")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	x := crossOptions{target: "aarch64-apple-darwin", bin: "my-tool", pkg: "tools", jobs: 1, release: true}
	want := []string{"cargo", "zigbuild", "--locked", "--target", x.target, "--target-dir", "target", "--bin", x.bin, "--jobs", "1", "--package", "tools", "--release"}
	for _, mode := range []string{"prepared", "nix", "setup"} {
		t.Run(mode, func(t *testing.T) {
			x.nix, x.setup = mode == "nix", mode == "setup"
			var opts runOptions
			argv, err := x.plan(cwd, &opts)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(opts.artifacts, []string{"nested/target/aarch64-apple-darwin/release/my-tool"}) || opts.verifyArtifact == nil {
				t.Fatalf("artifacts %v", opts.artifacts)
			}
			switch mode {
			case "nix":
				if !slices.Equal(argv, append([]string{"nix", "develop", "-c"}, want...)) || !slices.Equal(opts.tools, []string{"nix"}) {
					t.Fatalf("%v %v", argv, opts.tools)
				}
			case "setup":
				if !slices.Equal(argv[4:], append([]string{x.target}, want...)) || !strings.Contains(argv[2], "rustup target add") || !slices.Contains(opts.tools, "uv") {
					t.Fatalf("%v %v", argv, opts.tools)
				}
			default:
				if !slices.Equal(argv, want) {
					t.Fatalf("%v", argv)
				}
			}
		})
	}
}

func TestCrossRejectsBeforeProvisioning(t *testing.T) {
	home, _ := testHome(t)
	path := filepath.Join(home, "config.toml")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--bin"},
		{[]string{"--bin", "app", "--macos-min", "latest"}, "--macos-min"},
		{[]string{"--bin", "app", "--sdk-root", "relative"}, "--sdk-root"},
		{[]string{"--bin", "../other"}, "--bin"},
		{[]string{"--bin", "app", "-p", "--help"}, "--package"},
		{[]string{"--bin", "app", "--target", "unknown"}, "unsupported macOS target"},
		{[]string{"--bin", "app", "--setup", "--nix"}, "nix"},
		{[]string{"--bin", "app", "--builder", "other"}, "builder"},
		{[]string{"--bin", "app"}, "unknown provider"},
	} {
		_, err := run(path, append([]string{"cross", "--provision", "missing"}, tc.args...)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v", tc.args, err)
		}
	}
}

func TestCrossHeader(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var opts runOptions
	x := crossOptions{target: "x86_64-apple-darwin", bin: "app"}
	if _, err := x.plan(dir, &opts); err != nil {
		t.Fatal(err)
	}
	if opts.artifacts[0] != "target/x86_64-apple-darwin/debug/app" {
		t.Fatal(opts.artifacts)
	}
	for _, tc := range []struct {
		name  string
		magic uint32
		cpu   macho.Cpu
		kind  macho.Type
		size  int
		mode  os.FileMode
	}{
		{"ok", macho.Magic64, macho.CpuAmd64, macho.TypeExec, 32, 0700},
		{"wrong-cpu", macho.Magic64, macho.CpuArm64, macho.TypeExec, 32, 0700},
		{"wrong-kind", macho.Magic64, macho.CpuAmd64, macho.TypeObj, 32, 0700},
		{"wrong-format", 0, macho.CpuAmd64, macho.TypeExec, 32, 0700},
		{"short", macho.Magic64, macho.CpuAmd64, macho.TypeExec, 16, 0700},
		{"no-exec", macho.Magic64, macho.CpuAmd64, macho.TypeExec, 32, 0600},
	} {
		data := make([]byte, tc.size)
		binary.LittleEndian.PutUint32(data, tc.magic)
		binary.LittleEndian.PutUint32(data[4:], uint32(tc.cpu))
		binary.LittleEndian.PutUint32(data[12:], uint32(tc.kind))
		if err := root.WriteFile(tc.name, data, tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := opts.verifyArtifact(root, tc.name); (err == nil) != (tc.name == "ok") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestLocalPackaging(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "local packager")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf '%s' \"$1\"\necho diagnostic >&2\nexit 17\n"), 0700); err != nil {
		t.Fatal(err)
	}
	x := crossOptions{target: "aarch64-apple-darwin", bin: "example", packager: tool}
	var opts runOptions
	if _, err := x.plan(dir, &opts); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	binary := filepath.Join(dir, "with space; echo should-not-run")
	err := packageLocal(t.Context(), remote.Streams{Stdout: &out, Stderr: &diag}, opts.localPackage, binary)
	if err != ExitCode(17) || out.String() != binary || !strings.HasPrefix(diag.String(), "diagnostic\n") {
		t.Fatalf("status %v, stdout %q, stderr %q", err, out.String(), diag.String())
	}
	x.packager = "local packager"
	if _, err := x.plan(dir, &opts); err == nil {
		t.Fatal("accepted relative packager")
	}
}

func TestCrossSDK(t *testing.T) {
	x := crossOptions{target: "aarch64-apple-darwin", bin: "app", sdkRoot: "/opt/Apple SDK/MacOSX.sdk", minimum: "13.0", nix: true}
	argv, err := x.plan(t.TempDir(), &runOptions{})
	want := []string{"nix", "develop", "-c", "env", "SDKROOT=" + x.sdkRoot, "MACOSX_DEPLOYMENT_TARGET=13.0", "cargo", "zigbuild"}
	if err != nil || len(argv) < len(want) || !slices.Equal(argv[:len(want)], want) {
		t.Fatalf("got %q, %v", argv, err)
	}
}
