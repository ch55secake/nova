package remote

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestBoatNix(t *testing.T) {
	client := localSSH(t)
	home := os.Getenv("HOME")
	bin := filepath.Dir(home)
	// Keep even a broken test off the network and out of the host Nix store.
	for _, name := range []string{"mkdir", "mktemp", "rm", "id"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	stub := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -e\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	stub("flock", `: >&9`)
	stub("uname", `echo Linux x86_64`)
	stub("curl", `echo download >> "$HOME/events"`)
	stub("sha256sum", `read -r sha rest; test "$sha" = "$GOOD_SHA"`)
	stub("sudo", `exit 0`)
	stub("tar", `echo unpack >> "$HOME/events"
dir=$4/nix-2.34.1-x86_64-linux
mkdir -p "$dir"
/bin/cp "$HOME/installer" "$dir/install"`)
	stub("builder home/installer", `mkdir -p "$HOME/.nix-profile/bin"
echo '#!/bin/sh
case "$NIX_CONFIG" in *"nix-command flakes"*) echo "$@";; *) exit 7;; esac' > "$HOME/.nix-profile/bin/nix"
/bin/chmod +x "$HOME/.nix-profile/bin/nix"`)
	t.Setenv("PATH", bin)
	t.Setenv("GOOD_SHA", "wrong")
	client.admission = &build.Admission{}
	client.Requirements.Tools = []string{"nix"}
	probe := func() error { return client.checkRequirements(t.Context(), "linux/amd64") }
	if !needsNix([]string{"nix", "develop"}, nil) || !needsNix([]string{"make"}, []string{"nix"}) || needsNix([]string{"echo", "nix"}, nil) {
		t.Fatal("incorrect Nix selection")
	}
	if err := probe(); err == nil || client.admission.Failure != "required tools" {
		t.Fatal("non-Boat host bootstrapped Nix")
	}
	client.NativeBoat = true
	client.Requirements.Tools = nil
	run := &build.Run{Builder: "ephemeral:boat", Argv: []string{"nix", "develop"}}
	_, err := client.Run(t.Context(), run, workspace.Manifest{}, nil, 1, Streams{}, nil)
	if err == nil || len(run.Admissions) != 1 || run.Admissions[0].Failure != "Boat Nix setup" || !strings.Contains(client.Stderr.(*bytes.Buffer).String(), "checksum mismatch") {
		t.Fatalf("bad download: %v, %+v, %v", err, run.Admissions, client.Stderr)
	}
	client.Requirements.Tools = []string{"nix"}
	client.boatNix = true
	t.Setenv("GOOD_SHA", "92fc64a0740353215dec590508b9008cc8bd8e7c3d2b387a65da28146a78442f")
	for range 2 {
		if err := probe(); err != nil {
			t.Fatalf("prepare: %v, %v", err, client.Stderr)
		}
	}
	data, err := os.ReadFile(filepath.Join(home, "events"))
	if err != nil || string(data) != "download\ndownload\nunpack\n" {
		t.Fatalf("expected one verified installation: %s, %v", data, err)
	}
}

// A broken installation on a warm VM must not displace the queued job.
func testBoatNixFailure(t *testing.T, primary SSH, d Deployment) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	bin := t.TempDir()
	for name, script := range map[string]string{
		"uname": "echo Linux x86_64",
		"flock": "exit 0",
		"nix":   "echo 'broken store' >&2; exit 1",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	req := worker.Request{Protocol: worker.Protocol, MaxJobs: 1, Argv: []string{"sh", "-c", `printf %s "$HOME"; exit 23`},
		Tools: []string{"nix"}, Source: workspace.Manifest{ID: strings.Repeat("e", 64), Dir: "."}}
	hold, err := primary.start(ctx, d, req)
	if err != nil || hold.offer != worker.Reserved {
		t.Fatalf("hold primary: %v", err)
	}
	var diag, out bytes.Buffer
	primary.Stderr = &diag
	primary.Overflow = func(_ context.Context, _ io.Writer, _ Demand, reserve func(Fallback) error) error {
		defer func() { _ = hold.finish(context.Canceled) }()
		vm := SSH{Host: "vm", NativeBoat: true, Requirements: workspace.Requirements{Tools: req.Tools}}
		return reserve(Fallback{Name: "ephemeral:boat", Client: vm})
	}
	run := &build.Run{Builder: "primary", Started: time.Now(), Root: t.TempDir()}
	code, err := primary.schedule(ctx, d, req, run, Streams{&out, io.Discard}, nil)
	if err != nil || code != 23 || out.String() != os.Getenv("HOME") || !strings.Contains(diag.String(), "broken store") {
		t.Fatalf("status %d, error %v, output %q, diagnostics %q", code, err, out.String(), diag.String())
	}
	want := build.Admission{Builder: "ephemeral:boat", Status: "no offer", Failure: "Boat Nix setup"}
	if len(run.Admissions) != 2 || run.Admissions[1] != want {
		t.Fatalf("unexpected admissions: %+v", run.Admissions)
	}
}
