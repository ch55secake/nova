package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/workspace"
)

// Serve holds the workspace and builder slot through artifact retrieval.
// EOF releases the reservation, including while queued.
func Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var req Request
	dec := json.NewDecoder(in)
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	if req.Protocol != Protocol || len(req.Argv) == 0 || req.Argv[0] == "" || req.MaxJobs < 1 || !validSource(req.Source) {
		return errors.New("invalid execution request")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	synced := make(chan struct{})
	go func() {
		defer cancel()
		var start Start
		if err := dec.Decode(&start); err != nil || !start.Synced {
			return
		}
		close(synced)
		_, _ = io.Copy(io.Discard, in)
	}()

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := filepath.Join(home, req.Source.Path())
	// A second invocation for the same workspace must not occupy a builder
	// slot while waiting for the first invocation to finish.
	queued := time.Now()
	lock, err := acquire(ctx, filepath.Dir(root), 1)
	if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	defer func() { _ = lock.Close() }()
	slot, err := acquire(ctx, filepath.Join(home, ".nova", "slots"), req.MaxJobs)
	if err != nil {
		return fmt.Errorf("reserve builder: %w", err)
	}
	defer func() { _ = slot.Close() }()
	waited := time.Since(queued)
	ready, err := prepare(ctx, root, req.Source)
	if err != nil {
		return fmt.Errorf("prepare workspace: %w", err)
	}
	ready.Root, ready.Queue = root, waited
	enc := json.NewEncoder(out)
	if err := enc.Encode(ready); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case <-synced:
	}
	if req.Source.Git {
		if err := setHead(ctx, root, req.Source.Head); err != nil {
			return fmt.Errorf("set workspace revision: %w", err)
		}
	}
	return execute(ctx, cancel, enc, root, req)
}

func execute(ctx context.Context, cancel context.CancelFunc, enc *json.Encoder, root string, req Request) error {
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	cmd.Dir = filepath.Join(root, req.Source.Dir)
	if err := os.MkdirAll(cmd.Dir, 0o700); err != nil {
		return fmt.Errorf("create working directory: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	send := func(event Event) error {
		mu.Lock()
		defer mu.Unlock()
		err := enc.Encode(event)
		if err != nil {
			cancel()
		}
		return err
	}
	cmd.Stdout = stream{"stdout", send}
	cmd.Stderr = stream{"stderr", send}
	if err := ctx.Err(); err != nil {
		return err
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		code := 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = 127
		}
		message := fmt.Sprintf("nova: start command: %v\n", err)
		if err := send(Event{Type: "diagnostic", Data: []byte(message)}); err != nil {
			return err
		}
		return send(Event{Type: "exit", Code: code, Execution: time.Since(started)})
	}
	err := wait(ctx, cmd)
	result := Event{Type: "exit", Execution: time.Since(started)}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.Code = exit.ExitCode()
		if status := exit.Sys().(syscall.WaitStatus); status.Signaled() {
			result.Code = 128 + int(status.Signal())
		}
	} else if err != nil {
		return err
	}
	if result.Code != 0 || len(req.Artifacts) == 0 {
		return send(result)
	}
	if err := checkOutputs(root, req.Artifacts); err != nil {
		result.Type, result.Data = "artifact_error", []byte(err.Error())
		return send(result)
	}
	if err := send(result); err != nil {
		return err
	}
	// The client uses a separate rsync connection. Keep the workspace
	// reserved until it closes the control stream, even after exit status 0.
	<-ctx.Done()
	return nil
}

func checkOutputs(root string, paths []string) error {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	for _, path := range paths {
		if err := workspace.CheckArtifact(tree, path, true); err != nil {
			return fmt.Errorf("remote artifact %q: %w", path, err)
		}
	}
	return nil
}

type stream struct {
	name string
	send func(Event) error
}

func (s stream) Write(p []byte) (int, error) {
	if err := s.send(Event{Type: s.name, Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func wait(ctx context.Context, cmd *exec.Cmd) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}

	// Signal the whole group, including compiler children. A child may
	// ignore TERM and outlive the process leader even after Wait returns.
	group := -cmd.Process.Pid
	_ = syscall.Kill(group, syscall.SIGTERM)
	select {
	case err := <-done:
		_ = syscall.Kill(group, syscall.SIGKILL)
		return err
	case <-time.After(time.Second):
		_ = syscall.Kill(group, syscall.SIGKILL)
		return <-done
	}
}
