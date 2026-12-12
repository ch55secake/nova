package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

// Run keeps SSH's exit status separate from the workload's, including when
// the workload itself returns 255.
func (s SSH) Run(ctx context.Context, argv []string, project *workspace.Project, outputs []string, maxJobs int, stdout io.Writer) (int, error) {
	deployCtx, cancel := context.WithTimeout(ctx, time.Minute)
	d, err := s.Deploy(deployCtx)
	cancel()
	if err != nil {
		return 0, err
	}
	req := worker.Request{Protocol: worker.Protocol, Argv: argv, Source: project.Source, MaxJobs: maxJobs, Artifacts: outputs}
	return s.execute(ctx, d, req, project.Root, stdout)
}

func (s SSH) execute(ctx context.Context, d Deployment, req worker.Request, root string, stdout io.Writer) (int, error) {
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
	streamErr := s.sync(ctx, root, req, enc, dec)
	if streamErr == nil {
		code, streamErr = receive(dec, stdout, s.Stderr)
	}
	if streamErr == nil && code == 0 && len(req.Artifacts) > 0 {
		streamErr = s.retrieve(ctx, root, req.Source.Path(), req.Artifacts)
		_ = in.Close()
	}
	if streamErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if waitErr != nil && (streamErr == nil || errors.Is(streamErr, io.EOF)) {
		return 0, fmt.Errorf("SSH session on %s: %w", s.Host, waitErr)
	}
	return code, streamErr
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

func receive(dec *json.Decoder, stdout, stderr io.Writer) (int, error) {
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
		case "artifact_error":
			return 0, fmt.Errorf("retrieve artifacts: %s", event.Data)
		case "exit":
			if event.Code < 0 || event.Code > 255 {
				return 0, fmt.Errorf("invalid worker exit code %d", event.Code)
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
