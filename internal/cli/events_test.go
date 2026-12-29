package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/remote"
)

// Decode the CLI contract as a consumer would, without the worker protocol.
func readEvents(t *testing.T, out string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for line := range strings.Lines(out) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil || !strings.HasSuffix(line, "\n") {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		id, _ := event["build_id"].(string)
		if event["version"] != 1.0 || id == "" || len(events) > 0 && id != events[0]["build_id"] {
			t.Fatalf("invalid event envelope: %v", event)
		}
		if len(events) > 0 && events[len(events)-1]["type"] == "result" {
			t.Fatalf("unexpected event after result: %v", event)
		}
		events = append(events, event)
	}
	if len(events) == 0 || events[len(events)-1]["type"] != "result" {
		t.Fatalf("missing final result: %q", out)
	}
	return events
}

func TestJSONBuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out, diagnostics bytes.Buffer
	cmd := New("test")
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostics)
	r := &build.Run{
		Started: time.Now(), Builder: "mac-builder", Argv: []string{"make", "two words", "", "--json"},
		Root: "/local/tree", RemoteRoot: "/builder/tree", Dir: "apps/cli", Workspace: "workspace-a", MaxJobs: 3,
	}
	opts := runOptions{json: true}
	err := opts.observe(cmd, r, func(streams remote.Streams) error {
		for _, phase := range []string{build.Queued, build.Syncing, build.Running} {
			if phase == build.Syncing {
				r.Builder = "linux-builder"
			}
			if err := r.Enter(phase); err != nil {
				return err
			}
		}
		cmd.PrintErr("SSH diagnostic\n")
		for _, chunk := range []string{"one\n\"two\"\n", "\xe2", "\x82\xac\x00\xff"} {
			if _, err := streams.Stdout.Write([]byte(chunk)); err != nil {
				return err
			}
		}
		if _, err := streams.Stderr.Write([]byte("/builder/tree/apps/cli/src.go:1\n")); err != nil {
			return err
		}
		if !strings.Contains(out.String(), "src.go:1") {
			t.Fatal("output was buffered until command completion")
		}
		r.ExitCode = new(int)
		r.Execution = 25 * time.Microsecond
		r.Shared = &build.SharedResult{Status: "hit", Lookup: 20 * time.Microsecond, Read: 2048}
		r.CacheHit = new(true)
		if err := r.Enter(build.Retrieving); err != nil {
			return err
		}
		r.Artifacts = []build.Artifact{{Path: "bin/cli", Size: 2048}}
		r.Download = build.Transfer{Files: 1, Bytes: 512}
		return nil
	})
	if err != nil || diagnostics.String() != "SSH diagnostic\n" {
		t.Fatalf("build: %v, stderr: %q", err, diagnostics.String())
	}
	events := readEvents(t, out.String())
	var phases []string
	var root, remoteRoot string
	output := map[string]string{}
	for _, event := range events {
		switch event["type"] {
		case "phase":
			phases = append(phases, event["phase"].(string))
		case "workspace":
			if event["builder"] != "linux-builder" {
				t.Fatalf("wrong assigned builder: %v", event)
			}
			root, remoteRoot = event["local_root"].(string), event["remote_root"].(string)
			if root != r.Root || remoteRoot != r.RemoteRoot || event["dir"] != r.Dir || event["workspace_id"] != r.Workspace || event["max_jobs"] != 3.0 {
				t.Fatalf("wrong workspace: %v", event)
			}
		case "output":
			if root == "" {
				t.Fatal("output preceded workspace mapping")
			}
			data := event["data"].(string)
			switch event["encoding"] {
			case "base64":
				p, err := base64.StdEncoding.DecodeString(data)
				if err != nil {
					t.Fatal(err)
				}
				data = string(p)
			case "utf8":
			default:
				t.Fatalf("unknown output encoding: %v", event)
			}
			output[event["stream"].(string)] += data
		}
	}
	if !slices.Equal(phases, []string{"preparing", "queued", "syncing", "running", "retrieving"}) ||
		output["stdout"] != "one\n\"two\"\n€\x00\xff" || output["stderr"] != "/builder/tree/apps/cli/src.go:1\n" {
		t.Fatalf("phases: %v, output: %q", phases, output)
	}
	if a := events[len(events)-2]; a["type"] != "artifact" || a["path"] != "bin/cli" || a["size_bytes"] != 2048.0 {
		t.Fatalf("artifact: %v", a)
	}
	store := openStore(t)
	saved, err := store.Get(r.ID)
	last := events[len(events)-1]
	times := last["timings_ns"].(map[string]any)
	if saved.Shared == nil || *saved.Shared != *r.Shared || last["shared_cache"].(map[string]any)["read_bytes"] != 2048.0 {
		t.Fatalf("shared result: %+v %v", saved.Shared, last)
	}
	if err != nil || saved.Builder != "linux-builder" || last["builder"] != saved.Builder ||
		last["build_id"] != fmt.Sprint(saved.ID) || last["status"] != "succeeded" || last["exit_code"] != 0.0 ||
		times["execution"] != float64(saved.Execution) || times["total"] != float64(saved.Total) ||
		last["download"].(map[string]any)["bytes"] != 512.0 {
		t.Fatalf("result: %v, history: %+v, %v", last, saved, err)
	}
}

func TestJSONFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		phase, status string
		err           error
		exit          int
		commandExit   any
		diagnostic    any
	}{
		{"running", "failed", ExitCode(255), 255, 255.0, nil},
		{"running", "failed", ExitCode(1), 1, 1.0, nil},
		{"retrieving", "failed", errors.New("missing binary"), 1, 0.0, "missing binary"},
		{"running", "interrupted", remote.ErrInterrupted, 1, nil, remote.ErrInterrupted.Error()},
		{"running", "cancelled", context.Canceled, 130, nil, nil},
	} {
		var out bytes.Buffer
		ctx, cancel := context.WithCancel(t.Context())
		cmd := New("test")
		cmd.SetOut(&out)
		cmd.SetContext(ctx)
		r := &build.Run{Started: time.Now()}
		err := (runOptions{json: true}).observe(cmd, r, func(remote.Streams) error {
			if err := r.Enter(tc.phase); err != nil {
				return err
			}
			if tc.commandExit != nil {
				r.ExitCode = new(int(tc.commandExit.(float64)))
			}
			if tc.err == context.Canceled {
				cancel()
			}
			return tc.err
		})
		exit, _ := ExitStatus(ctx, err)
		cancel()
		events := readEvents(t, out.String())
		last := events[len(events)-1]
		if exit != tc.exit || last["exit_code"] != float64(exit) || last["status"] != tc.status ||
			last["failed_phase"] != tc.phase || last["command_exit_code"] != tc.commandExit || last["error"] != tc.diagnostic {
			t.Errorf("want %+v, got %v, process status %d", tc, last, exit)
		}
	}
}

func TestJSONFlags(t *testing.T) {
	home, _ := testHome(t)
	t.Chdir(t.TempDir())
	config := filepath.Join(home, "config.toml")
	if _, err := run(config, "builders", "add", "mac-builder"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(config, "builders", "add", "linux-builder", "--fallback", "mac-builder"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		builder string
		args    []string
	}{
		{"linux-builder", []string{"run", "--prefer", "linux-builder", "--json", "--artifact", "../outside", "--"}},
		{"linux-builder", []string{"--prefer", "linux-builder", "--json", "--artifact", "../outside"}},
		{"mac-builder", []string{"--json", "--artifact", "../outside"}},
	} {
		out, err := run(config, append(tc.args, "make", "two words", "", "--json", "--prefer", "other")...)
		events := readEvents(t, out)
		last := events[len(events)-1]
		if err == nil || !strings.Contains(err.Error(), "../outside") || last["error"] != err.Error() || last["failed_phase"] != "preparing" {
			t.Fatalf("preparation: %v, %v", last, err)
		}
		if len(events) != 2 || events[0]["builder"] != tc.builder ||
			!slices.Equal(events[0]["argv"].([]any), []any{"make", "two words", "", "--json", "--prefer", "other"}) {
			t.Fatalf("expected builder %s and unmodified arguments: %v", tc.builder, events[0])
		}
	}
	out, err := run(config, "run", "--json", "-b", "unknown", "--", "make")
	events := readEvents(t, out)
	if err == nil || len(events) != 1 || events[0]["error"] != err.Error() || !strings.HasPrefix(events[0]["build_id"].(string), "local-") {
		t.Fatalf("builder selection: %v, %v", events, err)
	}
}
