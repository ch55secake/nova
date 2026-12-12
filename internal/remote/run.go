package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

var ErrInterrupted = errors.New("SSH session interrupted")

// Run keeps SSH's exit status separate from the workload's, including when
// the workload itself returns 255.
func (s SSH) Run(ctx context.Context, run *build.Run, source workspace.Manifest, outputs []string, maxJobs int, stdout io.Writer) (int, error) {
	deployCtx, cancel := context.WithTimeout(ctx, time.Minute)
	d, err := s.Deploy(deployCtx)
	cancel()
	if err != nil {
		return 0, err
	}
	req := worker.Request{Protocol: worker.Protocol, Argv: run.Argv, Source: source, MaxJobs: maxJobs, Artifacts: outputs}
	return s.execute(ctx, d, req, run, stdout)
}

func (s SSH) execute(ctx context.Context, d Deployment, req worker.Request, run *build.Run, stdout io.Writer) (int, error) {
	run.Platform = d.Platform
	run.Enter(build.Queued)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// os/exec copies SSH diagnostics concurrently with worker output. Both
	// streams may even share a single non-thread-safe writer in a caller.
	var mu sync.Mutex
	s.Stderr = lockedWriter{&mu, s.Stderr}
	stdout = lockedWriter{&mu, stdout}
	// Only the locally computed digest enters the shell. The workload is
	// encoded on stdin, which stays open until cancellation or worker exit.
	cmd := s.Command(ctx, `exec "$HOME/.nova/workers/`+d.Digest+`/nova-worker" run`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return 0, err
	}
	// Let the worker clean up its process group before forcing SSH to exit.
	cmd.Cancel = in.Close
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start SSH on %s: %w", s.Host, err)
	}
	dec := json.NewDecoder(out)
	enc := json.NewEncoder(in)
	var code int
	streamErr := s.sync(ctx, run, req, enc, dec)
	if streamErr == nil {
		run.Enter(build.Running)
		code, streamErr = receive(dec, stdout, s.Stderr, run)
	}
	if streamErr == nil && code == 0 && len(req.Artifacts) > 0 {
		run.Enter(build.Retrieving)
		streamErr = s.retrieve(ctx, run, req.Source.Path(), req.Artifacts)
		_ = in.Close()
	}
	if streamErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if streamErr != nil && !errors.Is(streamErr, io.EOF) && !errors.Is(streamErr, io.ErrUnexpectedEOF) {
		return 0, streamErr
	}
	// A truncated stream can race our own cancellation of SSH. Prefer
	// the missing worker result over that secondary cancellation.
	if streamErr != nil && (waitErr == nil || errors.Is(waitErr, context.Canceled)) {
		return 0, fmt.Errorf("%w on %s: %w", ErrInterrupted, s.Host, streamErr)
	}
	if waitErr != nil {
		if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok && (exit.ExitCode() == 255 || exit.ExitCode() == -1) {
			return 0, fmt.Errorf("%w on %s: %w", ErrInterrupted, s.Host, waitErr)
		}
		return 0, fmt.Errorf("SSH session on %s: %w", s.Host, waitErr)
	}
	return code, nil
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

func receive(dec *json.Decoder, stdout, stderr io.Writer, run *build.Run) (int, error) {
	for {
		var event worker.Event
		if err := dec.Decode(&event); err != nil {
			return 0, fmt.Errorf("read worker response before exit: %w", err)
		}
		var dst io.Writer
		switch event.Type {
		case "stdout":
			dst = stdout
		case "stderr":
			dst = stderr
		case "exit", "artifact_error":
			if event.Code < 0 || event.Code > 255 {
				return 0, fmt.Errorf("invalid worker exit code %d", event.Code)
			}
			run.ExitCode, run.Execution = &event.Code, event.Execution
			if event.Type == "artifact_error" {
				run.Enter(build.Retrieving)
				return 0, fmt.Errorf("retrieve artifacts: %s", event.Data)
			}
			return event.Code, nil
		default:
			return 0, fmt.Errorf("unknown worker event %q", event.Type)
		}
		if _, err := dst.Write(event.Data); err != nil {
			return 0, fmt.Errorf("write %s: %w", event.Type, err)
		}
	}
}
