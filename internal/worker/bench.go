package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func fingerprint(ctx context.Context, base *exec.Cmd, probe string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-ec", probe)
	cmd.Dir, cmd.Env, cmd.Stderr = base.Dir, base.Env, base.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("probe toolchain: %w", err)
	}
	version := strings.TrimSpace(string(out))
	if version == "" {
		return "", errors.New("empty toolchain fingerprint")
	}
	return version, nil
}

func benchmark(ctx context.Context, root string, req Request, base *exec.Cmd) (int, error) {
	b := req.Bench
	if !slices.Contains(req.Source.Files, b.Edit) {
		return 0, fmt.Errorf("edit path %q not in source inventory", b.Edit)
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tree.Close() }()
	info, err := tree.Lstat(b.Edit)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("edit requires a regular file")
	}
	original, err := tree.ReadFile(b.Edit)
	if err != nil {
		return 0, err
	}
	b.Toolchain, err = fingerprint(ctx, base, b.Probe)
	if err != nil {
		return 0, err
	}
	for range b.Count {
		if err := benchRound(ctx, tree, original, req, base); err != nil {
			if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 {
				return exit.ExitCode(), nil
			}
			return 0, err
		}
	}
	return 0, nil
}

func benchRound(ctx context.Context, tree *os.Root, original []byte, req Request, base *exec.Cmd) (err error) {
	b := req.Bench
	target, err := os.MkdirTemp("", "nova-bench-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(target)) }()
	for i := range b.Samples {
		if i == 2 {
			defer func() { err = errors.Join(err, tree.WriteFile(b.Edit, original, 0600)) }()
			if err := tree.WriteFile(b.Edit, append(original, '\n'), 0600); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
		cmd.Dir, cmd.SysProcAttr, cmd.Stdout, cmd.Stderr = base.Dir, base.SysProcAttr, base.Stdout, base.Stderr
		cmd.Env = append(base.Environ(), b.TargetEnv+"="+target)
		start := time.Now()
		if err := cmd.Start(); err != nil {
			return err
		}
		if err := wait(ctx, cmd); err != nil {
			return err
		}
		b.Samples[i] = append(b.Samples[i], time.Since(start))
	}
	return nil
}
