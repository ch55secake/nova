package remote

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestWarmGreeting(t *testing.T) {
	client := localSSH(t)
	ctx := t.Context()
	d, err := client.Deploy(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "make build") {
			t.Skip("run make workers for embedded handshake")
		}
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	t.Setenv("NOVA_SSH_CALLS", calls)
	source := workspace.Manifest{ID: strings.Repeat("b", 64), Dir: "nested"}
	stop := errors.New("scan failed")
	if err := client.Warm(ctx, func() error { return stop }); !errors.Is(err, stop) || client.reuse != nil {
		t.Fatal("retained failed scan")
	}
	for _, stale := range []bool{false, true} {
		if stale {
			if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".nova", "workers", d.Digest, "nova-worker")); err != nil {
				t.Fatal(err)
			}
		}
		c := client
		if err := os.WriteFile(calls, nil, 0600); err != nil {
			t.Fatal(err)
		}
		c.Requirements.Tools = []string{"sh"}
		if err := c.Warm(ctx, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		r := &build.Run{Started: time.Now(), Root: dir, Argv: []string{"sh", "-c", `printf '%s' "$1"; printf diagnostic >&2; exit 37`, "_", "a b"}}
		code, err := c.Run(ctx, r, source, nil, 1, Streams{&stdout, &stderr}, nil)
		data, readErr := os.ReadFile(calls)
		if err != nil || code != 37 || stdout.String() != "a b" || stderr.String() != "diagnostic" || readErr != nil || !stale && string(data) != "ssh\n" {
			t.Fatalf("stale=%t, calls=%q, status=%d, streams %q %q, error %v, diag %v", stale, data, code, stdout.String(), stderr.String(), err, client.Stderr)
		}
	}
}

func BenchmarkStandalone(b *testing.B) {
	client := localSSH(b)
	if _, err := client.Deploy(b.Context()); err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	source := workspace.Manifest{ID: strings.Repeat("1", 64), Dir: "."}
	for _, name := range []string{"separate", "combined"} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				c := client
				if name == "combined" {
					if err := c.Warm(b.Context(), func() error { return nil }); err != nil {
						b.Fatal(err)
					}
				}
				r := &build.Run{Started: time.Now(), Root: dir, Argv: []string{"true"}}
				if code, err := c.Run(b.Context(), r, source, nil, 1, Streams{io.Discard, io.Discard}, nil); err != nil || code != 0 {
					b.Fatalf("status %d: %v", code, err)
				}
			}
		})
	}
}
