package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/config"
)

func testPool(t testing.TB) pool {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CHECK", "0")
	hook := func(name, script string) []string {
		return []string{"/bin/sh", "-ec", `test "$NOVA_LEASE_TTL_SECONDS" = 7200
echo "$0 $1" >> events
` + script, name}
	}
	provider := config.Provider{
		Create: hook("create", `echo "$1"`), Destroy: hook("destroy", ":"),
		Check: hook("check", `exit "$CHECK"`), Renew: hook("renew", ":"),
		IdleTimeout: "2h",
	}
	l := lease{provider: "test", policy: config.Policy{Providers: map[string]config.Provider{"test": provider}}}
	h, err := l.hooks(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return l.pool(h)
}

func TestWarmConcurrentLeases(t *testing.T) {
	p := testPool(t)
	ctx := t.Context()
	var host string
	err := p.run(ctx, func(b config.Builder) error {
		host = b.Host
		return p.run(ctx, func(other config.Builder) error {
			if other.Host != host {
				t.Fatal("started a second machine")
			}
			if err := p.manage(ctx, "stop", io.Discard); err == nil || !strings.Contains(err.Error(), "in use") {
				t.Fatalf("stop: %v", err)
			}
			return ExitCode(17)
		})
	})
	if !errors.Is(err, ExitCode(17)) {
		t.Fatalf("workload failure: %v", err)
	}
	var status bytes.Buffer
	if err := p.manage(ctx, "status", &status); err != nil || !strings.Contains(status.String(), "warm") {
		t.Fatalf("status: %s %v", status.String(), err)
	}
	if err := p.manage(ctx, "stop", io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.home, "events"))
	if err != nil || string(data) != "create "+host+"\nrenew "+host+"\ncheck "+host+"\ndestroy "+host+"\n" {
		t.Fatalf("unexpected lifecycle: %s %v", data, err)
	}
}

func TestWarmReplacement(t *testing.T) {
	p := testPool(t)
	ctx := t.Context()
	var hosts []string
	work := func(b config.Builder) error {
		hosts = append(hosts, b.Host)
		return nil
	}
	for _, code := range []string{"0", "1", "0", "3"} {
		t.Setenv("CHECK", code)
		if err := p.run(ctx, work); (err != nil) != (code == "1") {
			t.Fatalf("check %s: %v", code, err)
		}
	}
	if len(hosts) != 3 || hosts[0] != hosts[1] || hosts[1] == hosts[2] {
		t.Fatalf("expected replacement only after confirmed expiry: %v", hosts)
	}
}

func TestWarmLongBuild(t *testing.T) {
	p := testPool(t)
	p.ttl = time.Second
	p.Create = []string{"/bin/echo"}
	p.Renew = []string{"/bin/sh", "-c", "touch renewed"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := p.run(ctx, func(config.Builder) error {
		for {
			if _, err := os.Stat(filepath.Join(p.home, "renewed")); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(25 * time.Millisecond):
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
