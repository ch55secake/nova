package discovery

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestUncertainSelection(t *testing.T) {
	for _, command := range []string{
		"go test -p 1 ./...", "go test ./... -failfast", "go test -run ./...",
		"go test ./... -args foo", "go test ./... -coverprofile=out",
		"cargo test --workspace", "cargo test --locked -p sample --tests",
		"cargo test --locked -p sample --tests --no-fail-fast -- --test-threads=1",
	} {
		if Match(strings.Fields(command)) != nil {
			t.Errorf("unsafe split: %s", command)
		}
	}
	goTest := Match([]string{"go", "test", "-race", "./...", "-run", "A B"})
	if !slices.Equal(goTest.Probe, []string{"go", "list", "-race", "./..."}) {
		t.Fatal(goTest.Probe)
	}
	for _, data := range []string{"a\na\n", "a\n-b\n", "a\n...\n", "a\nb\nbad name\n"} {
		if goTest.Groups([]byte(data)) != nil {
			t.Errorf("accepted %q", data)
		}
	}
	cargo := Match(strings.Fields("cargo test --locked -p sample --tests --no-fail-fast"))
	if cargo.Groups([]byte(`{"packages":[{"name":"sample","targets":[{"kind":["lib"],"test":true,"name":"sample"},{"kind":["test"],"test":true,"name":"extra","required-features":["extra"]}]}]}`)) != nil {
		t.Fatal("partial target selection")
	}
}

func TestGoParity(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	write(t, "go.mod", "module example.org/sample\n\ngo 1.23\n")
	write(t, "a/a_test.go", `package a
import ("testing";"os")
var ready bool
func TestMain(m *testing.M){ready=true;os.Exit(m.Run())}
func TestSelected(t *testing.T){if !ready{t.Fatal()}}
func TestFiltered(t *testing.T){t.Fatal()}`)
	write(t, "b/b_test.go", `package b
import "testing"
func TestSelectedFailure(t *testing.T){t.Fatal()}
func TestSelectedSkip(t *testing.T){t.Skip()}`)
	parity(t, "go test -v -count=1 ./... -run Selected", `(?m)^--- (?:PASS|SKIP|FAIL): \w+`, 3, 1)
}

func TestCargoParity(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo unavailable")
	}
	t.Chdir(t.TempDir())
	t.Setenv("CARGO_NET_OFFLINE", "true")
	t.Setenv("CARGO_TARGET_DIR", filepath.Join(t.TempDir(), "target"))
	write(t, "Cargo.toml", "[package]\nname='sample'\nversion='0.1.0'\nedition='2021'\n")
	write(t, "Cargo.lock", "version = 3\n[[package]]\nname = \"sample\"\nversion = \"0.1.0\"\n")
	write(t, "src/lib.rs", `#[test] fn selected_unit() {}
#[test] #[ignore] fn selected_ignored(){panic!()}
#[test] fn filtered(){panic!()}`)
	write(t, "tests/features.rs", `#[test] fn selected_failure(){panic!()}`)
	const command = "cargo test --locked -p sample --tests --no-fail-fast -- selected"
	const pattern = `(?m)^test \w+ \.\.\. (?:ok|FAILED|ignored)`
	parity(t, command, pattern, 3, 101)
	parity(t, command+" --ignored", pattern, 1, 101)
}

func write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

// Compare native runner identities and outcomes as multisets, including
// ignored cases. Ordering across independent harnesses is immaterial.
func parity(t *testing.T, command, pattern string, count, code int) {
	t.Helper()
	run := func(argv []string) (string, int) {
		cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
		out, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			t.Log(string(exit.Stderr))
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	args := strings.Fields(command)
	re := regexp.MustCompile(pattern)
	original, status := run(args)
	want := re.FindAllString(original, -1)
	if status != code || len(want) != count {
		t.Fatalf("baseline %d: %s", status, original)
	}
	a := Match(args)
	data, status := run(a.Probe)
	if status != 0 {
		t.Fatalf("probe: %d", status)
	}
	groups := a.Groups([]byte(data))
	if len(groups) != 2 || groups[0].ID == groups[1].ID {
		t.Fatalf("groups: %+v", groups)
	}
	var got []string
	for _, g := range groups {
		out, exit := run(g.Argv)
		if status == 0 {
			status = exit
		}
		got = append(got, re.FindAllString(out, -1)...)
	}
	slices.Sort(got)
	slices.Sort(want)
	if status != code || !slices.Equal(got, want) {
		t.Fatalf("got %v (%d), want %v (%d)", got, status, want, code)
	}
}
