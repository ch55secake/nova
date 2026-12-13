package worker

import (
	"os"
	"os/exec"
	"path/filepath"
)

// Share compiler results, never Cargo's target directory or its build lock.
// Use an absolute wrapper path so nested commands can replace PATH.
func configureSccache(cmd *exec.Cmd) {
	for _, key := range []string{"RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"} {
		if _, set := os.LookupEnv(key); set {
			return
		}
	}
	wrapper, err := exec.LookPath("sccache")
	if err != nil || !filepath.IsAbs(wrapper) {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	env := append(cmd.Environ(), "RUSTC_WRAPPER="+wrapper)
	if _, set := os.LookupEnv("SCCACHE_ALLOW_INCREMENTAL"); !set {
		env = append(env, "SCCACHE_ALLOW_INCREMENTAL=1")
	}
	// Keep the default server and disk cache private to this builder user.
	// An explicitly configured server owns its own storage settings.
	_, port := os.LookupEnv("SCCACHE_SERVER_PORT")
	_, socket := os.LookupEnv("SCCACHE_SERVER_UDS")
	if !port && !socket {
		dir := filepath.Join(home, ".nova")
		env = append(env, "SCCACHE_SERVER_UDS="+filepath.Join(dir, "sccache.sock"))
		if _, set := os.LookupEnv("SCCACHE_DIR"); !set {
			env = append(env, "SCCACHE_DIR="+filepath.Join(dir, "sccache"))
		}
	}
	cmd.Env = env
}
