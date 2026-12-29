package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

var ErrInterrupted = errors.New("SSH session interrupted")

// Streams receive only the workload's bytes. SSH and Nova diagnostics
// always go to SSH.Stderr, even when the workload is being captured.
type Streams struct {
	Stdout io.Writer
	Stderr io.Writer
}

// All sessions and checkouts on a submitting machine share a turn. Don't
// disclose the hostname or tie this scheduling hint to workspace identity.
func originID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return ""
	}
	id := sha256.Sum256([]byte("nova-origin\x00" + strings.ToLower(host)))
	return fmt.Sprintf("%x", id[:16])
}

// Run keeps SSH's exit status separate from the workload's, including when
// the workload itself returns 255.
func (s SSH) Run(ctx context.Context, run *build.Run, source workspace.Manifest, outputs []string, maxJobs int, streams Streams, fallback *Fallback) (int, error) {
	req := worker.Request{Protocol: worker.Protocol, Argv: run.Argv, Source: source, MaxJobs: maxJobs, Artifacts: outputs, Bench: run.Bench, Profile: run.Profile}
	req.Origin = originID()
	req.TrackWorkspace, req.Tools = run.TrackWorkspace, s.Requirements.Tools
	if len(outputs) != 0 || s.SSHConfig != "" || s.Overflow != nil {
		s.Batch = nil
	}
	if s.reuse != nil {
		s.authorizeShared(&req)
		return s.schedule(ctx, Deployment{Platform: s.reuse.platform, Reused: true}, req, run, streams, fallback)
	}
	if s.Batch != nil {
		if err := ValidateRequirements(s.Requirements); err != nil {
			return 0, err
		}
		if s.borrow() {
			return s.schedule(ctx, Deployment{Platform: s.reuse.platform, Reused: true}, req, run, streams, fallback)
		}
	}
	for {
		// Explicit leases also need a record if setup fails before scheduling.
		s.admission = &build.Admission{Builder: run.Builder, Status: "no offer"}
		d, err := s.deployCommand(ctx, run.Argv)
		if err == nil {
			s.authorizeShared(&req)
			return s.schedule(ctx, d, req, run, streams, fallback)
		}
		if ctx.Err() != nil {
			return 0, err
		}
		run.Admissions = append(run.Admissions, *s.admission)
		if !errors.Is(err, errUnavailable) || fallback == nil || len(outputs) != 0 {
			return 0, err
		}
		_, _ = fmt.Fprintf(s.Stderr, "nova: %v; trying %s\n", err, fallback.Name)
		overflow := s.Overflow
		s = fallback.Client
		s.Overflow = overflow
		run.Builder = fallback.Name
		req.Fallback, req.MaxJobs = true, fallback.MaxJobs
		fallback = nil
	}
}

// Check the winning SSH route, not just the registration or preferred alias.
func (s SSH) authorizeShared(req *worker.Request) {
	if s.Shared == nil || len(req.Artifacts) != 1 || !slices.Contains(s.Shared.Hosts, s.Host) {
		return
	}
	req.Shared = s.Shared
	req.TrackWorkspace = false
	req.Source.Disposable = true
	var id [32]byte
	_, _ = rand.Read(id[:])
	req.Source.ID = fmt.Sprintf("%x", id)
}

func (s SSH) schedule(ctx context.Context, d Deployment, req worker.Request, run *build.Run, streams Streams, fallback *Fallback) (int, error) {
	run.Platform = d.Platform
	if err := run.Enter(build.Queued); err != nil {
		if s.reuse != nil {
			return 0, s.reuse.finish(err)
		}
		return 0, err
	}
	// os/exec copies SSH diagnostics concurrently with worker output. Both
	// streams may even share a single non-thread-safe writer in a caller.
	mu := new(sync.Mutex)
	if s.reuse != nil && s.reuse.writes != nil {
		mu = s.reuse.writes
	}
	if s.Batch != nil {
		mu = &s.Batch.writes
	}
	s.Stderr = LockedWriter(mu, s.Stderr)
	streams.Stdout = LockedWriter(mu, streams.Stdout)
	streams.Stderr = LockedWriter(mu, streams.Stderr)
	// Give each connection its own record. Collect them only after the
	// losing sessions and any in-flight provider callback have stopped.
	var attempts []*build.Admission
	track := func(name string) *build.Admission {
		a := &build.Admission{Builder: name, Status: "no offer"}
		mu.Lock()
		attempts = append(attempts, a)
		mu.Unlock()
		return a
	}
	defer func() {
		for _, a := range attempts {
			if len(attempts) == 1 && len(run.Admissions) == 0 && a.Reason == "" && a.Status == string(worker.Reserved) {
				continue
			}
			run.Admissions = append(run.Admissions, *a)
		}
	}()
	open := func(ctx context.Context, f Fallback) (*session, error) {
		f.Client.admission = track(f.Name)
		return f.open(ctx, s.Stderr, req)
	}
	s.admission = track(run.Builder)
	chosen, err := s.start(ctx, d, req)
	if errors.Is(err, errUnavailable) && fallback != nil && !req.Fallback && len(req.Artifacts) == 0 && ctx.Err() == nil {
		_, _ = fmt.Fprintf(s.Stderr, "nova: %v; trying %s\n", err, fallback.Name)
		chosen, err = open(ctx, *fallback)
		if err == nil {
			run.Builder, run.Platform = fallback.Name, chosen.platform
			fallback = nil
		}
	}
	if err != nil {
		return 0, err
	}
	if chosen.offer == worker.Busy {
		started := time.Now()
		var release func()
		var cloud string
		chosen, cloud, release, err = chosen.reserve(ctx, fallback, s.Overflow, open)
		defer release()
		if err != nil {
			return 0, chosen.finish(err)
		}
		if cloud != "" {
			run.Builder, run.Platform = cloud, chosen.platform
			run.Queue = time.Since(started)
		} else if fallback != nil && chosen.req.Fallback {
			run.Builder, run.Platform = fallback.Name, chosen.platform
			run.Queue = time.Since(started)
		}
	}
	return chosen.run(ctx, run, streams)
}

type session struct {
	SSH
	writes   *sync.Mutex
	hint     build.WorkspaceHint
	probe    *queueProbe
	wasBusy  bool
	platform string
	req      worker.Request
	offer    worker.Offer
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      io.Reader
	enc      *json.Encoder
	dec      *json.Decoder
	cancel   context.CancelFunc
	detach   func() bool
}

func (s SSH) start(ctx context.Context, d Deployment, req worker.Request) (*session, error) {
	req.Storage = s.Storage
	req.Light = s.Light
	if c := s.reuse; c != nil {
		s.reuse = nil
		c.SSH, c.req = s, req
		c.offer, c.hint, c.wasBusy, c.probe = "", build.WorkspaceHint{}, false, nil
		c.detach = context.AfterFunc(ctx, c.cancel)
		chosen, err := c.request()
		if err == nil || ctx.Err() != nil || errors.Is(err, errUnavailable) {
			return chosen, err
		}
		// An idle SSH connection may have gone away. No inventory or
		// start message has been sent, so a fresh reservation is safe.
		s.restoreRoutes()
		fresh, err := s.deployCommand(ctx, req.Argv)
		if err != nil {
			return nil, err
		}
		if fresh.Platform != d.Platform {
			return nil, fmt.Errorf("%w: %s changed platform", errUnavailable, s.Host)
		}
		d = fresh
	}
	// Only the locally computed digest enters the shell. The workload is
	// encoded on stdin, which stays open until cancellation or worker exit.
	mode := "run"
	if s.Batch != nil {
		mode = "batch"
	}
	c, err := s.openStream(ctx, `exec "$HOME/.nova/workers/`+d.Digest+`/nova-worker" `+mode)
	if err != nil {
		return nil, err
	}
	c.platform, c.req = d.Platform, req
	return c.request()
}

func (s SSH) openStream(ctx context.Context, script string) (*session, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := s.Command(ctx, script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		cancel()
		return nil, err
	}
	// Let the worker clean up its process group before forcing SSH to exit.
	cmd.Cancel = in.Close
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start SSH on %s: %w", s.Host, err)
	}
	c := &session{
		SSH: s, cmd: cmd, in: in, out: out,
		enc: json.NewEncoder(in), dec: json.NewDecoder(out), cancel: cancel,
	}
	return c, nil
}

func (c *session) request() (*session, error) {
	if err := c.enc.Encode(c.req); err != nil {
		return nil, c.finish(fmt.Errorf("send request to %s: %w", c.Host, err))
	}
	if err := c.readOffer(); err != nil {
		return nil, c.finish(err)
	}
	return c, nil
}

func (s *session) run(ctx context.Context, run *build.Run, streams Streams) (int, error) {
	var result worker.Event
	streamErr := s.sync(ctx, run)
	if streamErr == nil {
		result, streamErr = receive(s.dec, streams, s.Stderr, run)
	}
	if streamErr == nil && result.Code == 0 && len(s.req.Artifacts) > 0 {
		if streamErr = run.Enter(build.Retrieving); streamErr == nil {
			dest := run.Root
			if s.req.Source.Snapshot != "" {
				dest = s.req.Source.Snapshot
			}
			streamErr = s.retrieveInto(ctx, run, dest, result.File)
		}
		_ = s.in.Close()
	}
	if err := s.finish(streamErr); err != nil {
		return 0, err
	}
	return result.Code, nil
}

func (s *session) finish(streamErr error) error {
	if s.detach != nil {
		if !s.detach() && streamErr == nil {
			streamErr = context.Canceled
		}
		s.detach = nil
	}
	if streamErr == nil && s.Batch != nil {
		s.Batch.put(s)
		return nil
	}
	defer s.cancel()
	if streamErr != nil {
		s.cancel()
	}
	waitErr := s.cmd.Wait()
	if streamErr != nil && !errors.Is(streamErr, io.EOF) && !errors.Is(streamErr, io.ErrUnexpectedEOF) {
		return streamErr
	}
	// A truncated stream can race our own cancellation of SSH. Prefer
	// the missing worker result over that secondary cancellation.
	if streamErr != nil && (waitErr == nil || errors.Is(waitErr, context.Canceled)) {
		return fmt.Errorf("%w on %s: %w", ErrInterrupted, s.Host, streamErr)
	}
	if waitErr != nil {
		if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok && (exit.ExitCode() == 255 || exit.ExitCode() == -1) {
			return fmt.Errorf("%w on %s: %w", ErrInterrupted, s.Host, waitErr)
		}
		return fmt.Errorf("SSH session on %s: %w", s.Host, waitErr)
	}
	return nil
}

// LockedWriter serializes writes to streams that may share a destination.
func LockedWriter(mu *sync.Mutex, w io.Writer) io.Writer {
	return lockedWriter{mu, w}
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

func receive(dec *json.Decoder, streams Streams, diagnostics io.Writer, run *build.Run) (worker.Event, error) {
	if err := run.Enter(build.Running); err != nil {
		return worker.Event{}, err
	}
	for {
		var event worker.Event
		if err := dec.Decode(&event); err != nil {
			return worker.Event{}, fmt.Errorf("read worker response before exit: %w", err)
		}
		var dst io.Writer
		switch event.Type {
		case "stdout":
			dst = streams.Stdout
		case "stderr":
			dst = streams.Stderr
		case "diagnostic":
			dst = diagnostics
		case "exit", "artifact_error":
			return event, receiveResult(event, run, diagnostics)
		default:
			return worker.Event{}, fmt.Errorf("unknown worker event %q", event.Type)
		}
		if _, err := dst.Write(event.Data); err != nil {
			return worker.Event{}, fmt.Errorf("write %s: %w", event.Type, err)
		}
	}
}

func receiveResult(event worker.Event, run *build.Run, diagnostics io.Writer) error {
	if event.Code < 0 || event.Code > 255 {
		return fmt.Errorf("invalid worker exit code %d", event.Code)
	}
	run.ExitCode, run.Execution = &event.Code, event.Execution
	run.Usage = event.Usage
	run.CacheHit, run.Bench = event.CacheHit, event.Bench
	if event.Shared != nil {
		run.Shared = event.Shared
	}
	if run.Profile && len(event.Spans) > 0 {
		if _, err := build.Analyze(event.Spans, event.Execution); err == nil {
			run.Spans = event.Spans
		} else {
			_, _ = fmt.Fprintf(diagnostics, "nova: ignoring invalid profile: %v\n", err)
		}
	}
	if event.Type == "artifact_error" {
		if err := run.Enter(build.Retrieving); err != nil {
			return err
		}
		return fmt.Errorf("retrieve artifacts: %s", event.Data)
	}
	return nil
}
