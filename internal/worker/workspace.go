package worker

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ch55secake/nova/internal/workspace"
)

func validSource(m workspace.Manifest) bool {
	if g := m.Graph; g != nil {
		if _, err := hex.DecodeString(g.Base); err != nil || len(g.Base) != 64 || g.Token == "" || !m.Disposable || g.Count < 0 {
			return false
		}
	}
	if _, err := hex.DecodeString(m.ID); err != nil || len(m.ID) != 64 || !fs.ValidPath(m.Dir) {
		return false
	}
	if m.Head != "" {
		if _, err := hex.DecodeString(m.Head); err != nil || !m.Git || (len(m.Head) != 40 && len(m.Head) != 64) {
			return false
		}
	}
	return true
}

// Remove only names previously supplied by Nova. The workspace also contains
// generated files and compiler caches which must survive source deletions.
func reconcile(root string, files []string) error {
	dir := filepath.Dir(root)
	path := filepath.Join(dir, "files.json")
	currentJSON, err := json.Marshal(files)
	if err != nil {
		return err
	}
	var previous []string
	data, err := os.ReadFile(path)
	if err == nil {
		if bytes.Equal(data, currentJSON) {
			return nil
		}
		if err := json.Unmarshal(data, &previous); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	current := make(map[string]bool, len(files))
	for _, name := range files {
		current[name] = true
	}
	for _, name := range previous {
		if current[name] {
			continue
		}
		if !fs.ValidPath(name) || name == "." || strings.HasPrefix(name, ".git/") || name == ".git" {
			return fmt.Errorf("invalid manifest path %q", name)
		}
		if err := tree.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
		// Remove empty parents so a directory can turn back into a file.
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			if err := tree.Remove(parent); err != nil {
				break
			}
		}
	}
	// Record before upload: the next run can clean up a partial transfer.
	if err := os.WriteFile(path+".new", currentJSON, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func git(ctx context.Context, root string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func prepare(ctx context.Context, root string, src workspace.Manifest) (Ready, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Ready{}, err
	}
	if err := reconcile(root, src.Files); err != nil {
		return Ready{}, err
	}
	if !src.Git {
		return Ready{}, nil
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); os.IsNotExist(err) {
		args := []string{"init", "--quiet"}
		if len(src.Head) == 64 {
			args = append(args, "--object-format=sha256")
		}
		if err := git(ctx, root, args...); err != nil {
			return Ready{}, err
		}
	} else if err != nil {
		return Ready{}, err
	}
	need := src.Head != "" && git(ctx, root, "cat-file", "-e", src.Head+"^{commit}") != nil
	return Ready{NeedGit: need}, nil
}

// Update HEAD and the index without checking out any tracked file over the
// local working-tree contents supplied by rsync.
func setHead(ctx context.Context, root, head string, index *string) error {
	if head == "" {
		if err := git(ctx, root, "symbolic-ref", "HEAD", "refs/heads/nova-unborn"); err != nil {
			return err
		}
	} else if err := git(ctx, root, "update-ref", "--no-deref", "HEAD", head); err != nil {
		return err
	}
	if index == nil && head != "" {
		return git(ctx, root, "read-tree", "--reset", head)
	}
	if err := git(ctx, root, "read-tree", "--empty"); err != nil || index == nil || *index == "" {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "update-index", "-z", "--index-info")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(*index)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("restore Git index: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
