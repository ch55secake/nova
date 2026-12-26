package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func TestAdaptiveCheck(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	balanceFlags(cmd)
	p := &workspace.Project{Root: t.TempDir(), Source: workspace.Manifest{Dir: "."}}
	g, err := readGraph(strings.NewReader("serial=['make','check']\n[[tasks]]\nid='test'\nargv=['make','test']\n"), p)
	if err != nil {
		t.Fatal(err)
	}
	pick := func() checkChoice {
		ch, err := planCheck(cmd, p, g, func() (string, config.Builder, error) { return "primary", config.Builder{}, nil }, &config.Config{}, "auto", false)
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for i := range 6 {
		ch := pick()
		if ch.serial != (i%2 == 0) {
			t.Fatalf("sample %d: %+v", i, ch)
		}
		d := time.Second
		if ch.serial {
			d *= 2
		}
		if err := store.RecordCheck(ch.key, ch.serial, d); err != nil {
			t.Fatal(err)
		}
	}
	if pick().serial {
		t.Fatal("ignored repeated graph wins")
	}
	failed := pick()
	failed.finish(cmd, ExitCode(2))
	if !pick().serial {
		t.Fatal("selected a recently failed split")
	}
	if err := store.RecordCheck(failed.key, false, time.Second); err != nil {
		t.Fatal(err)
	}
	if pick().serial {
		t.Fatal("ignored successful explicit split")
	}
	g.Tasks[0].Argv[1] = "lint"
	if !pick().serial || !chooseSerial(time.Second, 950*time.Millisecond, 4, 5) {
		t.Fatal("stale plan or insufficient improvement")
	}
}

func benchmarkBuilder(b *testing.B) string {
	b.Helper()
	dir := b.TempDir()
	b.Chdir(b.TempDir())
	b.Setenv("HOME", dir)
	b.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	write := func(path, data string) {
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			b.Fatal(err)
		}
	}
	write(filepath.Join(dir, "ssh"), `#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != fixture ]; do shift; done
shift
cd "$HOME" || exit 1
if [ "$1" = rsync ]; then exec "$@"; fi
exec /bin/sh -c "$*"
`)
	cfg := filepath.Join(dir, "config.toml")
	write(cfg, "default_builder='local'\n[builders.local]\nhost='fixture'\nmax_jobs=2\n")
	return cfg
}

func BenchmarkCheckStrategies(b *testing.B) {
	cfg := benchmarkBuilder(b)
	const plan = `serial=["sh","-ec","sleep 0.4; echo one; sleep 0.4; echo two"]
[[tasks]]
id="one"
argv=["sh","-ec","sleep 0.4; echo one"]
[[tasks]]
id="two"
argv=["sh","-ec","sleep 0.4; echo two"]
`
	if err := os.WriteFile("nova.check.toml", []byte(plan), 0600); err != nil {
		b.Fatal(err)
	}
	for _, strategy := range []string{"serial", "parallel"} {
		b.Run(strategy, func(b *testing.B) {
			for b.Loop() {
				out, err := run(cfg, "check", "--strategy", strategy)
				if err != nil || !strings.Contains(out, "one\n") || !strings.Contains(out, "two\n") {
					b.Fatalf("%v: %s", err, out)
				}
			}
		})
	}
}
