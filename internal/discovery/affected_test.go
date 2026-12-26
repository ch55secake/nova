package discovery

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func inventoryFor(t *testing.T, command, file string) ([]string, *Impact, []byte) {
	t.Helper()
	adapter := Affected(strings.Fields(command), []string{file})
	if adapter == nil {
		t.Fatalf("unsupported %s", command)
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), adapter.Probe[0], adapter.Probe[1:]...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return adapter.Select(out, root), adapter, out
}

func TestAffectedGo(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	write(t, "go.mod", "module example.org/sample\n\ngo 1.23\n")
	write(t, "a/lib.go", "package a\n")
	write(t, "b/lib.go", "package b\nimport _ \"example.org/sample/a\"\n")
	write(t, "c/check_test.go", "package c_test\nimport _ \"example.org/sample/b\"\n")
	write(t, "other/lib.go", "package other\n")
	cmd := "go test -count=1 ./... -run Selected"
	got, a, data := inventoryFor(t, cmd, "a/lib.go")
	want := strings.Fields("go test -count=1 example.org/sample/a example.org/sample/b example.org/sample/c -run Selected")
	if !slices.Equal(got, want) {
		t.Fatalf("missing reverse test edges: %q; metadata: %s", got, data)
	}
	if a.Select(data, "/another-root") != nil || a.Select([]byte(`{"Dir":"unfinished`), "/") != nil {
		t.Fatal("accepted incomplete inventory")
	}
	if got, _, _ := inventoryFor(t, cmd, "missing.go"); got != nil {
		t.Fatal("unknown owner")
	}
}

func TestAffectedCargo(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo unavailable")
	}
	t.Chdir(t.TempDir())
	t.Setenv("CARGO_NET_OFFLINE", "true")
	write(t, "Cargo.toml", "[workspace]\nmembers=['api','app','other']\nresolver='2'\n")
	for _, pkg := range []string{"api", "app", "other"} {
		manifest := "[package]\nname='" + pkg + "'\nversion='0.1.0'\nedition='2021'\n"
		if pkg == "app" {
			manifest += "[dev-dependencies]\nrenamed={package='api',path='../api'}\n"
		}
		write(t, pkg+"/Cargo.toml", manifest)
		write(t, pkg+"/src/lib.rs", "")
	}
	write(t, "app/tests/add.rs", "#[test] fn it_works(){}")
	if out, err := exec.CommandContext(t.Context(), "cargo", "generate-lockfile", "--offline").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	got, _, _ := inventoryFor(t, "cargo test --locked --workspace -- --test-threads=4", "api/src/lib.rs")
	if !slices.Equal(got, strings.Fields("cargo test --locked -p api -p app -- --test-threads=4")) {
		t.Fatalf("dev dependency: %q", got)
	}
	got, _, _ = inventoryFor(t, "cargo test --locked -p app --tests --no-fail-fast -- it_works", "app/tests/add.rs")
	if !slices.Equal(got, strings.Fields("cargo test --locked -p app --test add --no-fail-fast -- it_works")) {
		t.Fatalf("harness: %q", got)
	}
}

func TestAffectedFallback(t *testing.T) {
	for _, tc := range []struct{ cmd, file string }{
		{"go test ./...", "go.mod"},
		{"go test -coverprofile=out ./...", "lib.go"},
		{"go test ./...", "../a.go"},
		{"cargo test --workspace", "api/src/lib.rs"},
		{"cargo test --locked --workspace", "api/build.rs"},
		{"cargo test --locked --workspace", "Cargo.lock"},
	} {
		if Affected(strings.Fields(tc.cmd), []string{tc.file}) != nil {
			t.Errorf("unsafe selection: %+v", tc)
		}
	}
}
