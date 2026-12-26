package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

// ExitCode propagates a remote failure without printing an extra diagnostic.
type ExitCode int

func (code ExitCode) Error() string {
	return fmt.Sprintf("command exited with status %d", code)
}

// ExitStatus is shared by the process and the terminal JSON event. Only
// failures in Nova itself need an additional diagnostic.
func ExitStatus(ctx context.Context, err error) (int, error) {
	if ctx.Err() != nil {
		return 130, nil
	}
	if err == nil {
		return 0, nil
	}
	if code, ok := errors.AsType[ExitCode](err); ok {
		return int(code), nil
	}
	return 1, err
}

type runOptions struct {
	batch          *remote.Batch
	localPackage   string
	verifyArtifact func(*os.Root, string) error
	sharedCache    bool
	shared         *config.SharedCache
	profile        bool
	scale          *config.Policy
	lease          *lease
	platform       string
	tools          []string
	cacheProbe     string
	snapshot       *workspace.Project
	result         *build.Run
	json           bool
	compact        bool
	artifacts      []string
	noArtifacts    bool
}

// Configuration and builder selection can fail before there is a history row.
func (opts runOptions) reject(cmd *cobra.Command, err error) error {
	if opts.json {
		r := &build.Run{Started: time.Now(), Status: build.Preparing}
		r.Finish(cmd.Context(), err, false)
		_ = newEvents(cmd.OutOrStdout()).finish(cmd.Context(), r, err)
	}
	return err
}

func (opts runOptions) dispatch(cmd *cobra.Command, args []string, resolve resolver, c *config.Config, selected, provider string) error {
	if opts.sharedCache {
		opts.shared = c.Policy.Shared
	}
	if opts.compact && opts.json {
		return opts.reject(cmd, fmt.Errorf("--compact and --json cannot be combined"))
	}
	if len(args) == 0 {
		if opts.json || cmd.HasParent() {
			return opts.reject(cmd, fmt.Errorf("expected a command; use nova run [flags] -- command [args...]"))
		}
		return cmd.Help()
	}
	if cmd.Flags().Changed("provision") {
		if _, ok := c.Policy.Providers[provider]; !ok {
			return opts.reject(cmd, fmt.Errorf("unknown provider %q; configure it in policy.toml", provider))
		}
		opts.lease = &lease{policy: c.Policy, provider: provider}
		return opts.runCommand(cmd, "ephemeral:"+provider, config.Builder{}, config.Builder{}, args)
	}
	name, b, err := resolve()
	if err != nil {
		return opts.reject(cmd, err)
	}
	if selected == "" && c.Policy.Autoscaling.Enabled {
		policy := c.Policy
		if cmd.Flags().Changed("predictive") {
			policy.Autoscaling.Predictive, _ = cmd.Flags().GetBool("predictive")
		}
		opts.scale = &policy
	}
	return opts.runCommand(cmd, name, b, c.Builders[b.Fallback], args)
}

func (opts runOptions) runCommand(cmd *cobra.Command, name string, builder, alternate config.Builder, argv []string) error {
	run := &build.Run{Started: time.Now(), Builder: name, Argv: argv, Profile: opts.profile}
	if opts.result != nil {
		run.Bench = opts.result.Bench
		defer func() { *opts.result = *run }()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return opts.reject(cmd, err)
	}
	run.Root, run.Project, run.Dir = cwd, filepath.Base(cwd), "."
	return opts.observe(cmd, run, func(streams remote.Streams) error {
		project := opts.snapshot
		if project == nil {
			project, err = workspace.Inspect(cwd)
			if err != nil {
				return fmt.Errorf("scan working tree: %w", err)
			}
		} else {
			copy := *project
			project = &copy
		}
		run.Root, run.Project, run.Dir = project.Root, filepath.Base(project.Root), project.Source.Dir
		outputs, requirements, err := opts.workload(project, argv)
		if err != nil {
			return err
		}
		connect := func(b config.Builder) remote.SSH {
			return remote.SSH{Multiplex: opts.lease == nil, VerifyArtifact: opts.verifyArtifact, Host: b.Host, SSHConfig: b.SSHConfig, Routes: b.Routes, Storage: b.Storage, Requirements: requirements, Stderr: cmd.ErrOrStderr()}
		}
		primary := connect(builder)
		if opts.snapshot == nil {
			scan := func() error {
				_, err := project.Inventory(cmd.Context())
				return err
			}
			if opts.lease == nil && opts.batch == nil && !opts.sharedCache {
				err = primary.Warm(cmd.Context(), scan)
			} else {
				err = scan()
			}
			if err != nil {
				return fmt.Errorf("scan working tree: %w", err)
			}
		}
		run.Workspace = project.Source.ID
		run.RepositoryID = project.RepositoryID
		run.RepositoryName = project.RepositoryName
		run.TrackWorkspace = opts.snapshot == nil && opts.lease == nil && run.Bench == nil
		project.Source.Sccache = run.Bench == nil && useSccache(cmd, project)
		if run.TrackWorkspace && opts.useCargoSeed(cmd, project) {
			project.Source.CargoSeed = project.CargoSeedScope()
		}
		run.Head, run.Branch, run.Dirty = project.Source.Head, project.Branch, project.Dirty
		execute := func(builder config.Builder) error {
			client := primary
			if opts.lease != nil {
				client = connect(builder)
			}
			if builder.JobLimit() == 0 && run.TrackWorkspace && len(outputs) == 0 && opts.cacheProbe == "" {
				client.Light = history.LightHint(cmd.Context(), run, time.Now())
			}
			client.Batch = opts.batch
			client.Shared = opts.sharedPolicy(run, builder.Host, outputs)
			if opts.scale != nil && overflowReason(opts.scale.Autoscaling, project, requirements, outputs) == "" {
				client.Overflow = autoOverflow(*opts.scale, run.ID, name, builder.Fallback, requirements)
			}
			var fallback *remote.Fallback
			if other := fallbackName(builder, outputs); other != "" {
				fallback = &remote.Fallback{Name: other, Client: connect(alternate), MaxJobs: alternate.JobLimit()}
				if run.TrackWorkspace {
					client.Affinity = func(ctx context.Context, platform string, hint build.WorkspaceHint, altPlatform string, altHint build.WorkspaceHint) *build.Affinity {
						run.Affinity = history.Forecast(ctx, run, history.Candidate{Name: name, Platform: platform, Hint: hint}, history.Candidate{Name: other, Platform: altPlatform, Hint: altHint}, time.Now())
						return run.Affinity
					}
				}
			}
			code, err := client.Run(cmd.Context(), run, project.Source, outputs, builder.JobLimit(), streams, fallback)
			if err != nil {
				return err
			}
			if code != 0 {
				return ExitCode(code)
			}
			return nil
		}
		if opts.lease != nil {
			err = opts.lease.run(cmd.Context(), cmd.ErrOrStderr(), execute)
		} else {
			err = execute(builder)
		}
		if err == nil && opts.localPackage != "" {
			return packageLocal(cmd.Context(), streams, opts.localPackage, filepath.Join(project.Root, outputs[0]))
		}
		return err
	})
}

func (opts runOptions) sharedPolicy(run *build.Run, host string, outputs []string) *config.SharedCache {
	if !opts.sharedCache {
		return nil
	}
	run.Shared = &build.SharedResult{Status: "bypass"}
	if opts.profile || !opts.shared.Allows(run.Root, run.Dir, run.Argv, outputs) {
		return nil
	}
	if opts.lease != nil {
		return opts.shared.ForLease(opts.lease.provider, host)
	}
	return opts.shared
}

func useSccache(cmd *cobra.Command, project *workspace.Project) bool {
	if cmd.Flags().Changed("sccache") {
		value, _ := cmd.Flags().GetBool("sccache")
		return value
	}
	return project.Source.Sccache
}

func (opts runOptions) useCargoSeed(cmd *cobra.Command, project *workspace.Project) bool {
	if cmd.Flags().Lookup("cargo-seed") == nil || cmd.Flags().Changed("provision") || opts.cacheProbe != "" || opts.sharedCache {
		return false
	}
	if cmd.Flags().Changed("cargo-seed") {
		value, _ := cmd.Flags().GetBool("cargo-seed")
		return value
	}
	return project.Cache.CargoSeed
}

func fallbackName(builder config.Builder, outputs []string) string {
	if len(outputs) > 0 {
		return ""
	}
	return builder.Fallback
}

func (opts runOptions) workload(project *workspace.Project, argv []string) ([]string, workspace.Requirements, error) {
	outputs, err := project.Outputs(argv, opts.artifacts, opts.noArtifacts)
	if err != nil {
		return nil, workspace.Requirements{}, err
	}
	if opts.cacheProbe != "" {
		if len(outputs) != 1 {
			return nil, workspace.Requirements{}, fmt.Errorf("--artifact-cache requires exactly one file artifact")
		}
		project.Source.CacheProbe = opts.cacheProbe
	}
	req, err := project.Requirements.With(opts.platform, opts.tools)
	if err == nil {
		err = remote.ValidateRequirements(req)
	}
	return outputs, req, err
}

func buildOrigin(terminal bool) string {
	if id := history.SessionID(); id != "" {
		return id
	}
	if terminal && os.Getenv("CI") == "" {
		return "manual"
	}
	return "unknown"
}

// Save each transition before publishing it so an event's build ID can be
// looked up immediately, even while the command is still running.
func (opts runOptions) observe(cmd *cobra.Command, run *build.Run, execute func(remote.Streams) error) error {
	in, ok := cmd.InOrStdin().(*os.File)
	run.Session = buildOrigin(ok && term.IsTerminal(in.Fd()))
	streams := remote.Streams{Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()}
	var events *eventStream
	if opts.json {
		events = newEvents(cmd.OutOrStdout())
		streams.Stdout = eventWriter{events, "stdout"}
		streams.Stderr = eventWriter{events, "stderr"}
	}
	store, historyErr := history.Open()
	run.OnPhase = func(r *build.Run) error {
		if store != nil {
			historyErr = store.Save(r)
		}
		if events != nil {
			return events.phase(r)
		}
		return nil
	}
	err := run.Enter(build.Preparing)
	var logs *history.Logs
	if err == nil && opts.compact {
		if historyErr != nil {
			err = fmt.Errorf("open history for --compact: %w", historyErr)
		} else {
			logs, err = history.CreateLogs(run.ID)
			if err == nil {
				streams = remote.Streams{Stdout: logs.Stdout, Stderr: logs.Stderr}
			}
		}
	}
	if err == nil {
		err = execute(streams)
	}
	run.Finish(cmd.Context(), err, errors.Is(err, remote.ErrInterrupted))
	if store != nil {
		historyErr = finishHistory(store, run)
	}
	if historyErr != nil {
		cmd.PrintErrf("nova: record build history: %v\n", historyErr)
	}
	if logs != nil {
		if logErr := compactResult(cmd, run, logs); logErr != nil {
			if err == nil {
				return logErr
			}
			cmd.PrintErrf("nova: %v\n", logErr)
		}
	}
	if events != nil {
		if writeErr := events.finish(cmd.Context(), run, err); err == nil {
			return writeErr
		}
	}
	return err
}
