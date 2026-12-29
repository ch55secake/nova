package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	boat "github.com/caelurium/boat-sdk-go"
	"github.com/ch55secake/nova/internal/config"
	"github.com/zalando/go-keyring"
)

func TestBuiltinBoatLogin(t *testing.T) {
	keyring.MockInit()
	_, dir := testHome(t)
	path := filepath.Join(dir, "config.toml")
	if out, err := run(path, "provider", "status", "boat"); err != nil || !strings.Contains(out, "no active lease") {
		t.Fatal(out, err)
	}
	load := func() pool {
		t.Helper()
		c, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		l := lease{policy: c.Policy, provider: "boat"}
		h, err := l.hooks(&bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		return l.pool(h)
	}
	native := load()
	if native.BoatClientID == "" || native.IdleTimeout != "2h" {
		t.Fatal("missing built-in provider")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const legacy = `[providers.boat]
idle_timeout = "1h"
create = ["/bin/false"]
check = ["/bin/false"]
renew = ["/bin/false"]
destroy = ["/bin/false"]
`
	policy := filepath.Join(dir, "policy.toml")
	if err := os.WriteFile(policy, []byte(legacy), 0400); err != nil {
		t.Fatal(err)
	}
	pending := load()
	if pending.BoatClientID != "" {
		t.Fatal("replaced hooks before login")
	}
	cmd := New("test")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd.SetArgs([]string{"--config", path, "provider", "login", "boat"})
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) || load().BoatClientID != "" {
		t.Fatalf("cancelled login: %v", err)
	}
	// A hook lease may have started while the browser was open.
	if err := native.save(sessionState{ID: newLeaseID(), Host: "hook"}); err != nil {
		t.Fatal(err)
	}
	if err := native.saveLogin(t.Context(), boat.Tokens{RefreshToken: "other"}); err == nil || !strings.Contains(err.Error(), "nova providers stop boat") {
		t.Fatalf("login with an unverifiable lease: %v", err)
	}
	if load().BoatClientID != "" {
		t.Fatal("switched an active hook lease to the native provider")
	}
	if err := os.Remove(filepath.Join(native.dir, "session.json")); err != nil {
		t.Fatal(err)
	}
	if err := native.saveLogin(t.Context(), boat.Tokens{RefreshToken: "mock"}); err != nil {
		t.Fatal(err)
	}
	if p := load(); p.BoatClientID != native.BoatClientID || p.IdleTimeout != "1h" || len(p.Create) > 0 {
		t.Fatal("did not switch to native Boat")
	}
	if err := pending.locked(t.Context(), func(sessionState) error {
		if pending.BoatClientID != native.BoatClientID {
			t.Fatal("queued command retained hooks from before login")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(policy); err != nil || string(data) != legacy {
		t.Fatal("modified user policy", err)
	}
}

func TestNativeBoatPolicy(t *testing.T) {
	keyring.MockInit()
	_, dir := testHome(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(extra string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "policy.toml"), []byte("[providers.cloud]\nboat_client_id='boatapp_test'\n"+extra), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "config.toml")
	for _, invalid := range []string{"", "idle_timeout='750h'", "idle_timeout='2h'\ncheck=['/bin/true']"} {
		write(invalid)
		if _, err := run(path, "providers", "status", "cloud"); err == nil || !strings.Contains(err.Error(), `provider "cloud"`) {
			t.Fatalf("invalid Boat policy %q: %v", invalid, err)
		}
	}
	write("idle_timeout='2h'")
	if _, err := run(path, "providers", "logout", "cloud"); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	l := lease{policy: c.Policy, provider: "cloud"}
	err = l.run(t.Context(), &bytes.Buffer{}, func(config.Builder) error {
		t.Fatal("dispatched while signed out")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "nova provider login cloud") {
		t.Fatal(err)
	}
	if output, err := run(path, "providers", "status", "cloud"); err != nil || !strings.Contains(output, "no active lease") {
		t.Fatal("failed creation left stale lease", output, err)
	}
}

func TestLeaseLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, host                      string
		createFail, cancel, destroyFail bool
		work                            error
	}{
		{name: "success", host: "temp"},
		{name: "partial creation", createFail: true},
		{name: "excluded", host: "PRIVATE.example"},
		{name: "invalid alias", host: "one two"},
		{name: "cancelled", host: "temp", cancel: true},
		{name: "cleanup failure", host: "temp", destroyFail: true},
		{name: "workload failure preserved", host: "temp", destroyFail: true, work: ExitCode(17)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("ALIAS", tc.host)
			t.Setenv("CREATE", "0")
			t.Setenv("DESTROY", "0")
			if tc.createFail {
				t.Setenv("CREATE", "2")
			}
			if tc.destroyFail {
				t.Setenv("DESTROY", "3")
			}
			p := config.Provider{
				Create:  []string{"/bin/sh", "-c", `echo "$1" > active; echo "$ALIAS"; exit "$CREATE"`, "create"},
				Destroy: []string{"/bin/sh", "-c", `test "$(cat active)" = "$1" || exit 4; mv active released; exit "$DESTROY"`, "destroy"},
			}
			l := lease{provider: "vm", policy: config.Policy{Providers: map[string]config.Provider{"vm": p}, Excluded: []string{"private"}}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var diag bytes.Buffer
			called := false
			err := l.run(ctx, &diag, func(b config.Builder) error {
				called = true
				if b.Host != "temp" || b.Fallback != "" {
					t.Fatalf("unexpected builder: %+v", b)
				}
				if tc.cancel {
					cancel()
					return ctx.Err()
				}
				return tc.work
			})
			if called != (tc.host == "temp") || (err == nil) != (tc.name == "success") {
				t.Fatalf("called=%v err=%v", called, err)
			}
			if tc.work != nil && (!errors.Is(err, tc.work) || !strings.Contains(diag.String(), "release vm lease")) {
				t.Fatalf("%v, %s", err, &diag)
			}
			if data, err := os.ReadFile(filepath.Join(home, "released")); err != nil || !strings.HasPrefix(string(data), "nova-") {
				t.Fatalf("not released: %s %v", data, err)
			}
		})
	}
}

func TestProviderOnlyFromUserPolicy(t *testing.T) {
	dir, _ := testHome(t)
	path := filepath.Join(dir, "config.toml")
	if _, err := run(path, "run", "--provision", "vm", "--", "true"); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("missing provider: %v", err)
	}
	if err := os.WriteFile(path, []byte("[providers.vm]\ncreate=['/bin/true']\ndestroy=['/bin/true']"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(path, "run", "--provision", "vm", "--", "true"); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("custom config accepted provider: %v", err)
	}
}
