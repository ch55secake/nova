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
)

// Serve handles one non-interactive command. After the request, the open
// control stream is the client's lease: EOF also cancels a disconnected run.
func Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var req Request
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	if req.Protocol != Protocol || len(req.Argv) == 0 || req.Argv[0] == "" || !filepath.IsLocal(req.Dir) {
		return errors.New("invalid execution request")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, in)
		cancel()
	}()

	// Until source sync supplies a workspace, isolate each invocation and
	// mirror only the caller's directory relative to its project root.
	root, err := os.MkdirTemp("", "nova-")
	if err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	cmd.Dir = filepath.Join(root, req.Dir)
	if err := os.MkdirAll(cmd.Dir, 0o700); err != nil {
		return fmt.Errorf("create working directory: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enc := json.NewEncoder(out)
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
	if err := cmd.Start(); err != nil {
		code := 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = 127
		}
		if _, err := fmt.Fprintf(cmd.Stderr, "nova: start command: %v\n", err); err != nil {
			return err
		}
		return send(Event{Type: "exit", Code: code})
	}
	err = wait(ctx, cmd)
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
		if status := exit.Sys().(syscall.WaitStatus); status.Signaled() {
			code = 128 + int(status.Signal())
		}
	} else if err != nil {
		return err
	}
	return send(Event{Type: "exit", Code: code})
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
