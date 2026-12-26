package remote

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/build"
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
	client.boatNix = true
	if err := probe(); err == nil || client.admission.Failure != "Boat Nix setup" || !strings.Contains(client.Stderr.(*bytes.Buffer).String(), "checksum mismatch") {
		t.Fatalf("bad download accepted: %v, %v", err, client.Stderr)
	}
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
