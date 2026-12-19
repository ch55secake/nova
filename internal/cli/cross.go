package cli

import (
	"context"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type crossOptions struct {
	jobs                       uint
	sdkRoot, minimum           string
	target, bin, pkg, packager string
	release, setup, nix        bool
}

func crossCommand(resolve resolver, c *config.Config, selected *string, opts *runOptions) *cobra.Command {
	var cross crossOptions
	var provider string
	cmd := &cobra.Command{
		Use:     "cross --bin NAME [flags]",
		Short:   "Cross-compile a Rust binary for macOS and retrieve the Mach-O executable",
		Args:    cobra.NoArgs,
		Example: "  nova cross --provision boat --bin hello --setup --release",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return opts.reject(cmd, err)
			}
			run := *opts
			argv, err := cross.plan(cwd, &run)
			if err != nil {
				return run.reject(cmd, err)
			}
			return run.dispatch(cmd, argv, resolve, c, *selected, provider)
		},
	}
	f := cmd.Flags()
	f.UintVarP(&cross.jobs, "jobs", "j", 0, "parallel Cargo jobs on the builder (zero uses the Cargo default)")
	f.StringVar(&cross.bin, "bin", "", "Cargo binary name (required)")
	f.StringVarP(&cross.pkg, "package", "p", "", "Cargo workspace package")
	f.StringVar(&cross.target, "target", "aarch64-apple-darwin", "Rust target (aarch64-apple-darwin or x86_64-apple-darwin)")
	f.BoolVar(&cross.release, "release", false, "build the release profile")
	f.BoolVar(&cross.setup, "setup", false, "add the target via rustup and fetch Zig and cargo-zigbuild via uv on the builder")
	f.BoolVar(&cross.nix, "nix", false, "use the project's Nix development shell on the builder")
	f.StringVar(&cross.sdkRoot, "sdk-root", "", "absolute macOS SDK directory on the builder")
	f.StringVar(&cross.minimum, "macos-min", "", "minimum macOS version, for example 13.0")
	f.StringVar(&cross.packager, "package-with", "", "absolute path of a local executable to receive the downloaded binary path")
	f.StringVar(&provider, "provision", "", "lease a temporary SSH builder from a user-configured provider")
	f.StringVar(&opts.platform, "platform", "", "required builder OS/architecture")
	f.BoolVar(&opts.json, "json", false, "stream newline-delimited JSON build events on stdout")
	f.Bool("sccache", false, "use the builder's sccache for Rust dependencies when available")
	cmd.MarkFlagsMutuallyExclusive("setup", "nix")
	return cmd
}

var macOSVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)

var cargoName = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_-]*$")

func (x crossOptions) plan(cwd string, opts *runOptions) ([]string, error) {
	var cpu macho.Cpu
	switch x.target {
	case "aarch64-apple-darwin":
		cpu = macho.CpuArm64
	case "x86_64-apple-darwin":
		cpu = macho.CpuAmd64
	default:
		return nil, fmt.Errorf("unsupported macOS target %q", x.target)
	}
	if !cargoName.MatchString(x.bin) || (x.pkg != "" && !cargoName.MatchString(x.pkg)) {
		return nil, fmt.Errorf("provide --bin NAME and optional --package NAME using letters, numbers, underscores or hyphens")
	}
	var argv []string
	if x.sdkRoot != "" || x.minimum != "" {
		argv = append(argv, "env")
		if x.sdkRoot != "" {
			if !filepath.IsAbs(x.sdkRoot) {
				return nil, fmt.Errorf("--sdk-root requires an absolute path on the builder")
			}
			argv = append(argv, "SDKROOT="+x.sdkRoot)
		}
		if x.minimum != "" {
			if !macOSVersion.MatchString(x.minimum) {
				return nil, fmt.Errorf("--macos-min requires a version such as 13.0")
			}
			argv = append(argv, "MACOSX_DEPLOYMENT_TARGET="+x.minimum)
		}
	}
	argv = append(argv, "cargo", "zigbuild", "--locked", "--target", x.target, "--target-dir", "target", "--bin", x.bin)
	if x.jobs > 0 {
		argv = append(argv, "--jobs", strconv.FormatUint(uint64(x.jobs), 10))
	}
	if x.pkg != "" {
		argv = append(argv, "--package", x.pkg)
	}
	profile := "debug"
	if x.release {
		profile = "release"
		argv = append(argv, "--release")
	}
	path, err := workspace.RelativeOutput(cwd, filepath.Join("target", x.target, profile, x.bin))
	if err != nil {
		return nil, err
	}
	if x.packager != "" {
		if !filepath.IsAbs(x.packager) {
			return nil, fmt.Errorf("--package-with requires an absolute executable path")
		}
		tool, err := exec.LookPath(x.packager)
		if err != nil {
			return nil, fmt.Errorf("local packager: %w", err)
		}
		tool, err = filepath.EvalSymlinks(tool)
		if err != nil {
			return nil, fmt.Errorf("resolve local packager: %w", err)
		}
		target, err := filepath.Abs(filepath.Join(cwd, "target"))
		if err != nil {
			return nil, err
		}
		if rel, err := filepath.Rel(target, tool); err == nil && filepath.IsLocal(rel) {
			return nil, fmt.Errorf("choose a local packager outside target/")
		}
		opts.localPackage = tool
	}
	opts.artifacts = []string{path}
	opts.verifyArtifact = func(root *os.Root, name string) error { return verifyMachO(root, name, cpu) }
	switch {
	case x.setup:
		opts.tools = []string{"rustup", "uv", "cargo"}
		argv = append([]string{"sh", "-ec", `rustup target add "$1"; shift; exec uv run --no-project --with cargo-zigbuild==0.25.1 --with ziglang==0.14.1 "$@"`, "nova-cross", x.target}, argv...)
	case x.nix:
		opts.tools = []string{"nix"}
		argv = append([]string{"nix", "develop", "-c"}, argv...)
	default:
		opts.tools = []string{"cargo", "cargo-zigbuild"}
	}
	return argv, nil
}

func verifyMachO(root *os.Root, name string, cpu macho.Cpu) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("expected an executable file")
	}
	var header [32]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return fmt.Errorf("read Mach-O header: %w", err)
	}
	u32 := binary.LittleEndian.Uint32
	if u32(header[:]) != macho.Magic64 || macho.Cpu(u32(header[4:])) != cpu || macho.Type(u32(header[12:])) != macho.TypeExec {
		return fmt.Errorf("expected a 64-bit Mach-O executable for %s", cpu)
	}
	return nil
}

func packageLocal(ctx context.Context, streams remote.Streams, tool, binary string) error {
	cmd := exec.CommandContext(ctx, tool, binary)
	cmd.Stdout, cmd.Stderr = streams.Stdout, streams.Stderr
	if err := cmd.Run(); err != nil {
		if failed, ok := errors.AsType[*exec.ExitError](err); ok && failed.ExitCode() > 0 {
			_, _ = fmt.Fprintf(streams.Stderr, "nova: local packaging with %s failed: %v\n", tool, err)
			return ExitCode(failed.ExitCode())
		}
		return fmt.Errorf("local packaging: %w", err)
	}
	return nil
}
