package workspace

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Routing shares only the decision to route commands. Scan still resolves
// configuration and workspace identity from the current checkout.
type Routing struct {
	Root       string
	repository string
	optOut     string
}

func DiscoverRouting(ctx context.Context, cwd string) (Routing, error) {
	out, err := git(ctx, cwd, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--absolute-git-dir")
	if err != nil {
		return Routing{}, err
	}
	paths := strings.Split(out, "\n")
	if len(paths) != 3 {
		return Routing{}, fmt.Errorf("cannot determine Git worktree paths")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Routing{}, err
	}
	// Include directory identity so a new clone or worktree reusing the same
	// path does not normally pick up its predecessor's preferences.
	marker := func(dir, suffix string) (string, error) {
		path, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			return "", err
		}
		key := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d:%d", path, st.Dev, st.Ino))
		return filepath.Join(home, ".nova", "routing", fmt.Sprintf("%x.%s", key, suffix)), nil
	}
	r := Routing{Root: paths[0]}
	r.repository, err = marker(paths[1], "enabled")
	if err != nil {
		return Routing{}, err
	}
	r.optOut, err = marker(paths[2], "disabled")
	return r, err
}

func (r Routing) Set(enable, worktree bool) error {
	path := r.repository
	if worktree {
		path = r.optOut
		enable = !enable // Restoring inheritance removes the local veto.
	}
	if !enable {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

func (r Routing) Status() (bool, string, error) {
	for _, rule := range []struct {
		path, source string
		enabled      bool
	}{
		{r.optOut, "worktree opt-out", false},
		{filepath.Join(r.Root, "nova.toml"), "nova.toml", true},
		{r.repository, "repository opt-in", true},
	} {
		info, err := os.Stat(rule.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, "", err
		}
		if !info.Mode().IsRegular() {
			return false, "", fmt.Errorf("%s is not a regular file", rule.path)
		}
		return rule.enabled, rule.source, nil
	}
	return false, "no opt-in", nil
}
