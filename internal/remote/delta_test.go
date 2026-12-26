package remote

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/delta"
	"github.com/ch55secake/nova/internal/worker"
)

func TestFailedDeltaKeepsInstalledFile(t *testing.T) {
	const path = "binary"
	root := t.TempDir()
	installed := filepath.Join(root, path)
	if err := os.WriteFile(installed, []byte("installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := make([]byte, delta.MinFile)
	chunks, err := delta.Scan(t.Context(), bytes.NewReader(contents), int64(len(contents)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		failure string
		want    error
	}{
		{"truncated", io.ErrUnexpectedEOF},
		{"corrupt", nil},
		{"cancelled", context.Canceled},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var wire bytes.Buffer
			event := worker.Event{Type: "exit", File: &delta.File{Size: int64(len(contents)), Mode: 0o755}}
			if err := json.NewEncoder(&wire).Encode(event); err != nil {
				t.Fatal(err)
			}
			if err := delta.WriteIndex(&wire, chunks); err != nil {
				t.Fatal(err)
			}
			payload := contents
			if tc.failure == "corrupt" {
				payload = bytes.Clone(contents)
				payload[len(payload)-1] ^= 1
			}
			w, _ := flate.NewWriter(&wire, flate.BestSpeed)
			if _, err := w.Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			s := session{out: &wire, dec: json.NewDecoder(&wire), enc: json.NewEncoder(io.Discard)}
			s.req.Artifacts = []string{path}
			switch tc.failure {
			case "truncated":
				// Even a missing end marker after all data must fail.
				wire.Truncate(wire.Len() - 1)
			case "cancelled":
				s.enc = json.NewEncoder(&cancelWriter{cancel: cancel})
			}
			var result worker.Event
			if err := s.dec.Decode(&result); err != nil {
				t.Fatal(err)
			}
			run := &build.Run{Root: root}
			err := s.retrieveInto(ctx, run, root, result.File)
			if err == nil || len(run.Artifacts) != 0 {
				t.Fatalf("accepted %s update: %+v", tc.failure, run.Artifacts)
			}
			if tc.want != nil && !errors.Is(err, tc.want) || tc.want == nil && !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(installed); err != nil || string(got) != "installed" {
				t.Fatal("failed update replaced the installed file", err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
				t.Fatal("staging directory left behind", err)
			}
		})
	}
}
