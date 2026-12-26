package worker

import (
	"os"
	"os/exec"
	"path/filepath"
)

// Share compiler results, never Cargo's target directory or its build lock.
// Use an absolute wrapper path so nested commands can replace PATH.
func configureSccache(cmd *exec.Cmd) bool {
	for _, key := range []string{"RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	wrapper, err := exec.LookPath("sccache")
	if err != nil || !filepath.IsAbs(wrapper) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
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
	return true
}

// An inferred wrapper must not take precedence over a user or project
// Cargo configuration. Cargo reads configs from every ancestor and CARGO_HOME.
func allowAutoWrapper(dir string) bool {
	for _, key := range []string{"RUSTC_WORKSPACE_WRAPPER", "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER", "CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR"} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	unconfigured := func(dir string) bool {
		for _, file := range []string{"config", "config.toml"} {
			if _, err := os.Lstat(filepath.Join(dir, file)); !os.IsNotExist(err) {
				return false
			}
		}
		return true
	}
	if home := os.Getenv("CARGO_HOME"); home != "" && (!filepath.IsAbs(home) || !unconfigured(home)) {
		return false
	}
	for {
		if !unconfigured(filepath.Join(dir, ".cargo")) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
}
