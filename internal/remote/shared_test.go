package remote

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestSharedTrust(t *testing.T) {
	s := &config.SharedCache{Hosts: []string{"primary"}, Providers: []string{"pool"}, Project: "/private/project", Dir: ".", Command: []string{"build"}, Output: "bin"}
	if s.ForLease("unknown", "primary") != nil {
		t.Fatal("untrusted provider")
	}
	for _, policy := range []*config.SharedCache{s, s.ForLease("pool", "temporary")} {
		req := worker.Request{Artifacts: []string{"bin"}, TrackWorkspace: true}
		SSH{Host: "alternate", Shared: policy}.authorizeShared(&req)
		if req.Shared != nil || req.Source.Disposable {
			t.Fatal("untrusted route")
		}
		SSH{Host: policy.Hosts[0], Shared: policy}.authorizeShared(&req)
		if req.Shared == nil || !req.Source.Disposable || req.TrackWorkspace {
			t.Fatal("missing isolation")
		}
		raw, err := json.Marshal(req)
		if err != nil || bytes.Contains(raw, []byte("/private/project")) {
			t.Fatal("sent local policy")
		}
	}
}

// Two loopback hosts have distinct HOME, workspace and compiler caches.
// Include worker startup, source sync and retrieval in each wall time.
func testSharedResults(t *testing.T, one, two SSH, d Deployment) {
	root := t.TempDir()
	var source strings.Builder
	source.WriteString("package sample\n")
	for i := range 1500 {
		fmt.Fprintf(&source, "func F%d(x int) int { return x+%d }\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(root, "sample.go"), []byte(source.String()), 0600); err != nil {
		t.Fatal(err)
	}
	policy := &config.SharedCache{Path: t.TempDir(), Namespace: "test", Identity: filepath.Join(t.TempDir(), "identity"), EntryMiB: 8, MaxMiB: 16}
	if err := os.Mkdir(filepath.Join(policy.Path, "nova-v1-test"), 0700); err != nil {
		t.Fatal(err)
	}
	helper := `#!/bin/sh
echo secret >&2
printf '{"toolchain":"%s","target":"native","environment":"fixed","flags":"trimpath","dependencies":"none"}' "$(go version)"
`
	if err := os.WriteFile(policy.Identity, []byte(helper), 0700); err != nil {
		t.Fatal(err)
	}
	req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Artifacts: []string{"out.o"},
		Source: workspace.Manifest{ID: strings.Repeat("e", 64), Dir: ".", Files: []string{"sample.go"}},
		Argv:   []string{"sh", "-ec", `go tool compile -trimpath "$PWD" -o out.o sample.go; echo compiled`}}
	var expected []byte
	run := func(label string, host SSH, want string) {
		t.Helper()
		req.Shared = nil
		req.Source.Disposable = want != ""
		if want != "" {
			req.Shared = policy
		}
		var stdout, stderr bytes.Buffer
		host.Stderr = &stderr
		r := &build.Run{Started: time.Now(), Root: root}
		code, err := host.schedule(t.Context(), d, req, r, Streams{&stdout, &stderr}, nil)
		t.Logf("%s: wall %s, shared %+v", label, time.Since(r.Started), r.Shared)
		if err != nil || code != 0 || strings.Contains(stderr.String(), "secret") {
			t.Fatalf("run: %v %d %s", err, code, stderr.String())
		}
		if want != "" && (r.Shared == nil || r.Shared.Status != want || r.CacheHit == nil || *r.CacheHit != (want == "hit")) {
			t.Fatalf("cache: %+v", r.Shared)
		}
		if (stdout.String() == "compiled\n") != (want != "hit") {
			t.Fatalf("unexpected execution: %q", stdout.String())
		}
		data, err := os.ReadFile(filepath.Join(root, "out.o"))
		if err != nil || len(data) == 0 {
			t.Fatalf("retrieve: %v", err)
		}
		if want == "miss" {
			expected = data
		}
		if want == "hit" && (!bytes.Equal(expected, data) || r.Shared.Read != int64(len(data))) {
			t.Fatal("wrong shared output")
		}
		if err := os.Remove(filepath.Join(root, "out.o")); err != nil {
			t.Fatal(err)
		}
	}
	run("fresh", one, "")
	run("warm", one, "")
	run("populate", one, "miss")
	run("fresh second host", two, "hit")
	run("warm first host", one, "hit")
}
