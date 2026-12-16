package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestToolIdentity(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "compiler")
	req := Request{TrackWorkspace: true, Argv: []string{"sh"}, Tools: []string{tool}}
	if toolIdentity(req) != "" {
		t.Fatal("missing tool accepted")
	}
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	before := toolIdentity(req)
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 123\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if before == "" || before == toolIdentity(req) {
		t.Fatal("tool change not detected")
	}
	req.Source.Disposable = true
	if toolIdentity(req) != "" {
		t.Fatal("tracked disposable workspace")
	}
}
