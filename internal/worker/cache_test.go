package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestCompilerCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	for _, key := range []string{"RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER", "SCCACHE_SERVER_UDS", "SCCACHE_SERVER_PORT", "SCCACHE_DIR"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	command := func() *exec.Cmd {
		cmd := exec.Command("/bin/sh")
		configureSccache(cmd)
		return cmd
	}
	if command().Env != nil {
		t.Fatal("missing sccache should leave the environment alone")
	}
	wrapper := filepath.Join(home, "sccache")
	if err := os.WriteFile(wrapper, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	env := command().Env
	for _, want := range []string{"RUSTC_WRAPPER=" + wrapper, "SCCACHE_DIR=" + home + "/.nova/sccache", "SCCACHE_SERVER_UDS=" + home + "/.nova/sccache.sock"} {
		if !slices.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	t.Setenv("SCCACHE_SERVER_PORT", "4444")
	if slices.Contains(command().Env, "SCCACHE_SERVER_UDS="+home+"/.nova/sccache.sock") {
		t.Fatal("overrode configured server")
	}
	t.Setenv("RUSTC_WRAPPER", "")
	if command().Env != nil {
		t.Fatal("overrode explicitly disabled wrapper")
	}
}

func TestAutomaticWrapperRespectsConfig(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"CARGO_HOME", "RUSTC_WORKSPACE_WRAPPER", "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER", "CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	if !allowAutoWrapper(dir) {
		t.Fatal("unexpected configuration")
	}
	if err := os.Mkdir(filepath.Join(dir, ".cargo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".cargo/config.toml"), []byte("[build]\nrustc-wrapper='custom'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if allowAutoWrapper(filepath.Join(dir, "nested")) {
		t.Fatal("replaced existing wrapper")
	}
}
