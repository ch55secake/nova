package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/config"
)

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
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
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
