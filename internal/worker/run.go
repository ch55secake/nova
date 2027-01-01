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
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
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
	return serve(ctx, in, out, dec, req, nil)
}

// ServeBatch shares only the control stream. The previous request has
// released its locks before the next one can enter admission.
func ServeBatch(ctx context.Context, in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(in)
	var req Request
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("read batch request: %w", err)
	}
	for {
		if req.Fallback || len(req.Artifacts) != 0 {
			return errors.New("batch requires a primary request without artifacts")
		}
		for _, tool := range req.Tools {
			if _, err := exec.LookPath(tool); err != nil {
				return json.NewEncoder(out).Encode(SlotOffer{Status: MissingTool})
			}
		}
		next := make(chan Request, 1)
		if err := serve(ctx, in, out, dec, req, next); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case r, ok := <-next:
			if !ok {
				return nil
			}
			req = r
		}
	}
}

func serve(ctx context.Context, in io.Reader, out io.Writer, dec *json.Decoder, req Request, next chan<- Request) error {
	if req.Protocol != Protocol || len(req.Argv) == 0 || req.Argv[0] == "" || req.MaxJobs < 0 || !validSource(req.Source) {
		return errors.New("invalid execution request")
	}
	enc := json.NewEncoder(out)
	offer := SlotOffer{}
	sendOffer := func(status Offer, dir string) error {
		offer.Status = status
		if dir != "" {
			offer.Hint.Tools = toolIdentity(req)
		}
		if offer.Hint.Tools != "" && dir != "" {
			offer.Hint.Generation = generation(dir, false)
		}
		return enc.Encode(offer)
	}
	if req.Fallback {
		if _, err := exec.LookPath(req.Argv[0]); err != nil {
			return sendOffer(Unavailable, "")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	selected := make(chan Prepare, 1)
	queries := make(chan PressureQuery)
	admitted := make(chan struct{})
	synced := make(chan struct{})
	fetch := make(chan []byte, 1)
	go func() {
		defer cancel()
		if next != nil {
			defer close(next)
		}
		for {
			var inventory Prepare
			if err := dec.Decode(&inventory); err != nil {
				return
			}
			if inventory.Pressure == nil {
				selected <- inventory
				break
			}
			select {
			case queries <- *inventory.Pressure:
			case <-admitted: // a final poll crossed the reservation
			case <-ctx.Done():
				return
			}
		}
		var start Start
		if err := dec.Decode(&start); err != nil || !start.Synced {
			return
		}
		close(synced)
		if len(req.Artifacts) == 1 {
			// An optional chunk request follows Start. EOF still cancels the
			// command or releases a reservation held for rsync.
			var want []byte
			if err := dec.Decode(&want); err != nil {
				return
			}
			fetch <- want
		}
		if next != nil {
			// The client sends another request only after a terminal event.
			// Reading ahead also detects a lost SSH session during execution.
			var following Request
			if dec.Decode(&following) == nil {
				next <- following
			}
		} else {
			_, _ = io.Copy(io.Discard, in)
		}
	}()

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	queued := time.Now()
	dir := filepath.Dir(filepath.Join(home, req.Source.Path()))
	request := queueRequest{Worktree: dir, MaxJobs: req.MaxJobs, Origin: req.Origin}
	if req.MaxJobs == 0 && !req.Fallback && req.Light.Generation != "" && req.Light.Tools != "" {
		request.Light = req.Light.Tools == toolIdentity(req) && req.Light.Generation == generation(dir, false)
	}
	r, err := reserveRequest(ctx, filepath.Join(home, ".nova", "slots"), request, func(info QueueInfo) error {
		offer.Queue = info
		return sendOffer(Busy, dir)
	}, pressureStream{queries: queries, reply: func(sustained time.Duration) error {
		return enc.Encode(SlotOffer{Status: Pressure, Sustained: sustained})
	}})
	close(admitted)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("reserve builder and workspace: %w", err)
	}
	defer r.release()
	offer.Queue = QueueInfo{Limit: r.limit}
	ok, err := admitStorage(ctx, filepath.Join(home, ".nova"), req.Storage)
	if err != nil {
		return fmt.Errorf("check builder storage: %w", err)
	}
	if !ok {
		return sendOffer(LowSpace, "")
	}
	waited := time.Since(queued)
	req.Source = req.Source.Replica(r.replica)
	root := filepath.Join(home, req.Source.Path())
	if err := sendOffer(Reserved, filepath.Dir(root)); err != nil {
		return err
	}
	var compare bool
	select {
	case <-ctx.Done():
		return nil
	case inventory := <-selected:
		req.Source.Files = inventory.Files
		req.Source.Index = inventory.Index
		if g := req.Source.Graph; g != nil {
			g.Give, g.Take = inventory.Give, inventory.Take
		}
		compare = inventory.Compare
	}
	marker := offer.Hint.Generation
	if offer.Hint.Tools != "" && marker == "" {
		marker = generation(filepath.Dir(root), true)
	}
	if req.Source.Disposable {
		// Only the selected worker owns this per-attempt source directory.
		defer func() { _ = os.RemoveAll(filepath.Dir(root)) }()
	} else {
		// A failed sync, cancellation or non-participating command must not
		// leave this replica advertised as a successful seed.
		_ = os.Remove(filepath.Join(filepath.Dir(root), seedMarker))
	}
	if err := synchronize(ctx, home, root, req.Source, enc, synced, compare, Ready{
		Root: root, Queue: waited, Generation: marker, Replica: r.replica, MaxJobs: r.limit,
	}); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	if g := req.Source.Graph; g != nil && len(g.Take) > 0 {
		if err := graphLinks(ctx, root, g, false); err != nil {
			return fmt.Errorf("read intermediate output: %w", err)
		}
	}
	return execute(ctx, cancel, func(e Event) error {
		if e.Type == "exit" && e.Code == 0 && len(req.Artifacts) == 1 {
			return sendFile(ctx, root, req.Artifacts[0], e, out, fetch)
		}
		return enc.Encode(e)
	}, root, req)
}

func synchronize(ctx context.Context, home, root string, src workspace.Manifest, enc *json.Encoder, synced <-chan struct{}, compare bool, ready Ready) error {
	base := root
	var prep Ready
	var err error
	if g := src.Graph; g != nil {
		if g.Count > len(src.Files) {
			return errors.New("invalid graph inventory")
		}
		if g.Count != len(src.Files) {
			if err := os.MkdirAll(root, 0700); err != nil {
				return err
			}
		}
		base = filepath.Join(home, g.Path())
		lock, err := lockSnapshot(ctx, filepath.Dir(base))
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
		prep, err = prepareSnapshot(ctx, base, src)
		if err != nil {
			return fmt.Errorf("prepare snapshot: %w", err)
		}
	} else {
		prep, err = prepare(ctx, root, src)
	}
	if err != nil {
		return fmt.Errorf("prepare workspace: %w", err)
	}
	ready.NeedGit, ready.GraphHit = prep.NeedGit, prep.GraphHit
	if err := enc.Encode(ready); err != nil {
		return err
	}
	if compare {
		if err := enc.Encode(workspace.SourceChecksums(ctx, root, src.Files)); err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return nil
	case <-synced:
	}
	if !ready.GraphHit {
		if src.Git {
			if err := setHead(ctx, base, src.Head, src.Index); err != nil {
				return fmt.Errorf("set workspace revision: %w", err)
			}
		}
		// Eviction uses the last sync even when only file contents changed.
		now := time.Now()
		_ = os.Chtimes(filepath.Join(filepath.Dir(base), "files.json"), now, now)
	}
	if g := src.Graph; g != nil {
		if !ready.GraphHit {
			if err := os.WriteFile(filepath.Join(filepath.Dir(base), graphMarker), []byte(g.Token), 0600); err != nil {
				return err
			}
		}
		if err := copyTree(ctx, base, root); err != nil {
			return fmt.Errorf("clone task snapshot: %w", err)
		}
	}
	return nil
}

func execute(ctx context.Context, cancel context.CancelFunc, write func(Event) error, root string, req Request) error {
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	cmd.Dir = filepath.Join(root, req.Source.Dir)
	wrapped := req.Source.Sccache && (!req.Source.AutoSccache || allowAutoWrapper(cmd.Dir)) && configureSccache(cmd)
	if err := os.MkdirAll(cmd.Dir, 0o700); err != nil {
		return fmt.Errorf("create working directory: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	send := func(event Event) error {
		mu.Lock()
		defer mu.Unlock()
		if event.Usage != nil {
			event.Usage.Sccache = wrapped
		}
		err := write(event)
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
	if req.Bench != nil {
		code, err := benchmark(ctx, root, req, cmd)
		if err != nil {
			return fmt.Errorf("benchmark: %w", err)
		}
		return send(Event{Type: "exit", Code: code, Execution: time.Since(started), Bench: req.Bench})
	}
	return runAction(ctx, cmd, root, req, send, started)
}

func runAction(ctx context.Context, cmd *exec.Cmd, root string, req Request, send func(Event) error, started time.Time) error {
	result := Event{Type: "exit"}
	cache, err := prepareCache(ctx, cmd, root, req, &result)
	if err != nil {
		return err
	}
	if cache != nil {
		defer func() { _ = cache.tree.Close() }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if result.CacheHit != nil && *result.CacheHit {
		if err := send(Event{Type: "diagnostic", Data: []byte("nova: artifact cache hit\n")}); err != nil {
			return err
		}
		result.Execution = time.Since(started)
		return holdOutputs(ctx, send, result)
	}
	seed := cargoSeedKey(ctx, root, req)
	seeded := false
	if seed != "" {
		if req.Source.Graph != nil {
			seeded = graphSeed(ctx, root, seed, req.Storage.FreeGiB, false)
		} else {
			seeded = seedCargo(ctx, root, seed, req.Storage.FreeGiB)
		}
	}
	if seeded {
		if err := send(Event{Type: "diagnostic", Data: []byte("nova: seeded Cargo cache using copy-on-write\n")}); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := runProcess(ctx, cmd, req.Profile, send, started, &result); err != nil {
		return err
	}
	if result.Usage != nil {
		result.Usage.CargoSeed = seeded
	}
	if result.Code != 0 {
		return send(result)
	}
	if len(req.Artifacts) != 0 {
		if err := checkOutputs(root, req.Artifacts); err != nil {
			result.Type, result.Data = "artifact_error", []byte(err.Error())
			return send(result)
		}
	}
	// Cargo can update the lockfile during the command.
	if g := req.Source.Graph; g != nil && len(g.Give) > 0 {
		if err := graphLinks(ctx, root, g, true); err != nil {
			result.Type, result.Data = "artifact_error", []byte("stage intermediate output: "+err.Error())
			return send(result)
		}
	}
	if seed != "" && ctx.Err() == nil && cargoSeedKey(ctx, root, req) == seed {
		if req.Source.Graph != nil {
			graphSeed(ctx, root, seed, req.Storage.FreeGiB, true)
		} else {
			markCargoSeed(root, seed)
		}
	}
	if len(req.Artifacts) == 0 {
		return send(result)
	}
	if cache != nil && ctx.Err() == nil {
		if err := cache.save(); err != nil {
			message := fmt.Sprintf("nova: could not cache artifact: %v\n", err)
			if err := send(Event{Type: "diagnostic", Data: []byte(message)}); err != nil {
				return err
			}
		}
	}
	return holdOutputs(ctx, send, result)
}

func runProcess(ctx context.Context, cmd *exec.Cmd, profileEnabled bool, send func(Event) error, started time.Time, result *Event) error {
	var profile *os.File
	if profileEnabled {
		var err error
		profile, err = os.CreateTemp("", "nova-profile-*")
		if err != nil {
			if err := send(Event{Type: "diagnostic", Data: fmt.Appendf(nil, "nova: cannot create timing file; continuing without a profile: %v\n", err)}); err != nil {
				return err
			}
		} else {
			defer func() { _ = profile.Close(); _ = os.Remove(profile.Name()) }()
			cmd.Env = append(cmd.Environ(), "NOVA_PROFILE="+profile.Name())
		}
	}
	_, pressure := builderMemory()
	launch := time.Now()
	if err := cmd.Start(); err != nil {
		code := 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = 127
		}
		message := fmt.Sprintf("nova: cannot start command on builder: %v", err)
		if errors.Is(err, exec.ErrNotFound) {
			message += "\nCheck the builder's PATH or run nova --help for Nova commands."
		}
		message += "\n"
		if err := send(Event{Type: "diagnostic", Data: []byte(message)}); err != nil {
			return err
		}
		result.Code, result.Execution = code, time.Since(started)
		return nil
	}
	err := wait(ctx, cmd)
	result.Execution = time.Since(started)
	if state := cmd.ProcessState; state != nil {
		if usage, ok := state.SysUsage().(*syscall.Rusage); ok {
			rss := usage.Maxrss
			if runtime.GOOS == "linux" {
				rss *= 1024
			}
			_, after := builderMemory()
			setup := launch.Sub(started)
			result.Usage = &build.Usage{Setup: setup, Wall: result.Execution - setup,
				CPU: state.UserTime() + state.SystemTime(), MaxRSS: rss, Pressure: pressure || after}
		}
	}
	if profile != nil {
		spans, profileErr := readProfile(profile, result.Execution)
		if profileErr != nil {
			if err := send(Event{Type: "diagnostic", Data: []byte("nova: invalid timing file; continuing without a profile\n")}); err != nil {
				return err
			}
		} else {
			result.Spans = spans
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.Code = exit.ExitCode()
		if status := exit.Sys().(syscall.WaitStatus); status.Signaled() {
			result.Code = 128 + int(status.Signal())
		}
	} else if err != nil {
		return err
	}
	return nil
}

func holdOutputs(ctx context.Context, send func(Event) error, result Event) error {
	if err := send(result); err != nil {
		return err
	}
	// Keep the workspace reserved through retrieval and verification, even
	// after exit status 0. The client closes the control stream when done.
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
