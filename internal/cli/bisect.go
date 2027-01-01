package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func bisectCommand(resolve resolver, c *config.Config) *cobra.Command {
	var good, bad string
	var attempts, badExit int
	cmd := &cobra.Command{Use: "bisect [flags] --good REV --bad REV -- command [args...]", Short: "Find the first consistently failing first-parent commit", Args: commandArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if good == "" || bad == "" || attempts < 2 || badExit < 1 || badExit >= 125 {
			return fmt.Errorf("supply --good and --bad, at least two attempts and a --bad-exit from 1 to 124")
		}
		name, builder, err := resolve()
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		revs, err := firstParentRange(ctx, good, bad)
		if err != nil {
			return err
		}
		prefix, err := bisectGit(ctx, "rev-parse", "--show-prefix")
		if err != nil {
			return err
		}
		diag := displayFor(cmd.ErrOrStderr())
		diag.message("bisect %s..%s (failure exit %d)", revs[0], revs[len(revs)-1], badExit)
		diag.field("Command", commandLine(args))
		var batch remote.Batch
		defer batch.Close()
		first, err := findRegression(revs, attempts, badExit, func(rev string) (int, error) {
			var r build.Run
			err := withRevision(ctx, rev, prefix, func(p *workspace.Project) error {
				opts := runOptions{batch: &batch, snapshot: p, result: &r, noArtifacts: true}
				runErr := opts.runCommand(cmd, name, builder, c.Builders[builder.Fallback], args)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if runErr != nil {
					if _, ok := errors.AsType[ExitCode](runErr); !ok {
						return runErr
					}
				}
				return nil
			})
			if err != nil {
				return 0, err
			}
			if r.ExitCode == nil {
				return 0, errors.New("missing test exit status")
			}
			// Let the first reservation select the machine. Changing it mid-search
			// would confound platform or compiler changes with source changes.
			name = r.Builder
			builder = c.Builders[name]
			builder.Fallback = ""
			diag.message("%s: exit %d on %s (%s, #%d)", rev, *r.ExitCode, name, r.Platform, r.ID)
			return *r.ExitCode, nil
		})
		if err != nil {
			return err
		}
		diag.message("first bad commit: %s", first)
		return nil
	}}
	cmd.Example = "  nova bisect --good HEAD~10 --bad HEAD -- go test ./..."
	cmd.Flags().StringVar(&good, "good", "", "known passing revision `REV`")
	cmd.Flags().StringVar(&bad, "bad", "", "known failing revision `REV`")
	cmd.Flags().IntVar(&attempts, "attempts", 2, "require `N` consistent results per revision")
	cmd.Flags().IntVar(&badExit, "bad-exit", 1, "expected failure exit `CODE`, e.g. 101 for Cargo")
	return cmd
}

func findRegression(revs []string, attempts, badExit int, run func(string) (int, error)) (string, error) {
	test := func(rev string) (bool, error) {
		previous := -1
		for range attempts {
			code, err := run(rev)
			if err != nil {
				return false, fmt.Errorf("inconclusive at %s: %w", rev, err)
			}
			if code != 0 && code != badExit {
				return false, fmt.Errorf("inconclusive at %s: unexpected exit %d", rev, code)
			}
			if previous >= 0 && previous != code {
				return false, fmt.Errorf("inconclusive at %s: flaky test (exits %d and %d)", rev, previous, code)
			}
			previous = code
		}
		return previous == badExit, nil
	}
	lo, hi := 0, len(revs)-1
	for _, i := range []int{lo, hi} {
		failed, err := test(revs[i])
		if err != nil {
			return "", err
		}
		if failed != (i == hi) {
			return "", fmt.Errorf("inconclusive: %s did not reproduce its expected outcome", revs[i])
		}
	}
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		failed, err := test(revs[mid])
		if err != nil {
			return "", err
		}
		if failed {
			hi = mid
		} else {
			lo = mid
		}
	}
	return revs[hi], nil
}

func bisectGit(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func firstParentRange(ctx context.Context, good, bad string) ([]string, error) {
	resolve := func(ref string) (string, error) {
		return bisectGit(ctx, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	}
	lo, err := resolve(good)
	if err != nil {
		return nil, err
	}
	hi, err := resolve(bad)
	if err != nil {
		return nil, err
	}
	out, err := bisectGit(ctx, "rev-list", "--reverse", "--first-parent", lo+".."+hi)
	if err != nil {
		return nil, err
	}
	revs := strings.Fields(out)
	if len(revs) > 0 {
		parent, err := resolve(revs[0] + "^1")
		if err == nil && parent == lo {
			return append([]string{lo}, revs...), nil
		}
	}
	return nil, fmt.Errorf("--good must precede --bad on its first-parent history")
}

func withRevision(ctx context.Context, rev, prefix string, run func(*workspace.Project) error) (err error) {
	dir, err := os.MkdirTemp("", "nova-bisect-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	tree := filepath.Join(dir, "checkout")
	if _, err := bisectGit(ctx, "worktree", "add", "--quiet", "--detach", tree, rev); err != nil {
		return err
	}
	defer func() {
		_, cleanup := bisectGit(context.WithoutCancel(ctx), "worktree", "remove", "--force", tree)
		err = errors.Join(err, cleanup)
	}()
	cwd := filepath.Join(tree, prefix)
	info, err := os.Stat(cwd)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", prefix)
	}
	p, err := workspace.Scan(ctx, cwd)
	if err != nil {
		return err
	}
	if p.Source.Head != rev || p.Dirty {
		return fmt.Errorf("expected clean checkout of %s", rev)
	}
	p.Source.Disposable = true
	return run(p)
}
