package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/ch55secake/nova/internal/build"
)

// The public stream is independent of the worker protocol. All writes happen
// synchronously on the client execution loop, in the order Nova observes them.
type eventStream struct {
	enc *json.Encoder
	id  string
}

func newEvents(out io.Writer) *eventStream {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return &eventStream{enc: enc}
}

func (s *eventStream) emit(kind string, fields map[string]any) error {
	if s.id == "" {
		// History can be unavailable or a request can fail before insertion.
		s.id = "local-" + rand.Text()
	}
	fields["version"], fields["build_id"], fields["type"] = 1, s.id, kind
	if err := s.enc.Encode(fields); err != nil {
		return fmt.Errorf("write %s event: %w", kind, err)
	}
	return nil
}

func (s *eventStream) phase(r *build.Run) error {
	fields := map[string]any{"phase": r.Status, "elapsed_ns": r.Total}
	switch r.Status {
	case build.Preparing:
		if r.ID != 0 {
			s.id = strconv.FormatInt(r.ID, 10)
		}
		fields["builder"], fields["argv"] = r.Builder, r.Argv
	case build.Syncing:
		// The worker has just reserved the workspace. Publish its exact
		// path before any output that might refer to it.
		if err := s.emit("workspace", map[string]any{
			"builder":      r.Builder,
			"workspace_id": r.Workspace, "platform": r.Platform, "max_jobs": r.MaxJobs,
			"local_root": r.Root, "remote_root": r.RemoteRoot, "dir": r.Dir,
		}); err != nil {
			return err
		}
	}
	return s.emit("phase", fields)
}

type eventWriter struct {
	events *eventStream
	stream string
}

func (w eventWriter) Write(p []byte) (int, error) {
	// A chunk can split a UTF-8 sequence. JSON encodes []byte as base64
	// without inserting replacement characters or buffering the next chunk.
	fields := map[string]any{"stream": w.stream}
	if utf8.Valid(p) {
		fields["encoding"], fields["data"] = "utf8", string(p)
	} else {
		fields["encoding"], fields["data"] = "base64", p
	}
	if err := w.events.emit("output", fields); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *eventStream) finish(ctx context.Context, r *build.Run, err error) error {
	for _, a := range r.Artifacts {
		if err := s.emit("artifact", map[string]any{"path": a.Path, "size_bytes": a.Size}); err != nil {
			return err
		}
	}
	code, diagnostic := ExitStatus(ctx, err)
	fields := map[string]any{
		"status": r.Status, "exit_code": code,
		"timings_ns": map[string]any{
			"queue": r.Queue, "sync": r.Sync, "execution": r.Execution,
			"retrieval": r.Retrieval, "total": r.Total,
		},
		"upload":   map[string]int64{"files": r.Upload.Files, "bytes": r.Upload.Bytes},
		"download": map[string]int64{"files": r.Download.Files, "bytes": r.Download.Bytes},
	}
	if r.Usage != nil {
		fields["usage"] = r.Usage
	}
	if r.Shared != nil {
		fields["shared_cache"] = r.Shared
	}
	if r.Builder != "" {
		fields["builder"] = r.Builder
	}
	if r.ExitCode != nil && r.Status != "cancelled" {
		fields["command_exit_code"] = *r.ExitCode
	}
	if r.FailedPhase != "" {
		fields["failed_phase"] = r.FailedPhase
	}
	if diagnostic != nil {
		fields["error"] = diagnostic.Error()
	}
	return s.emit("result", fields)
}
