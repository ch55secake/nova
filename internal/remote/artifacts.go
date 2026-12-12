package remote

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ch55secake/nova/internal/workspace"
)

func (s SSH) retrieve(ctx context.Context, root, source string, paths []string) error {
	local, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open artifact destination: %w", err)
	}
	defer func() { _ = local.Close() }()
	for _, path := range paths {
		if err := workspace.CheckArtifact(local, path, false); err != nil {
			return fmt.Errorf("local artifact %q: %w", path, err)
		}
	}

	// Stage on the destination filesystem so interrupted transfers never
	// truncate an existing binary. Only the workspace ID enters the SSH
	// command; artifact names travel as a NUL-delimited list on stdin.
	stage, err := os.MkdirTemp(root, ".nova-artifacts-")
	if err != nil {
		return fmt.Errorf("stage artifacts: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	// The project is the staging directory's parent. Reuse unchanged local
	// files by checksum rather than downloading a warm build again.
	cmd := exec.CommandContext(ctx, "rsync", "-rltpc", "--link-dest=..", "--from0", "--files-from=-",
		"-e", transferSSH, s.Host+":"+source+"/", stage+"/")
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
	cmd.Stderr = s.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("retrieve artifacts from %s: %w", s.Host, err)
	}
	if err := checkStaged(stage, paths); err != nil {
		return fmt.Errorf("verify artifacts: %w", err)
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := local.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create destination for %q: %w", path, err)
		}
		if err := publish(local, filepath.Join(filepath.Base(stage), path), path); err != nil {
			return fmt.Errorf("install artifact %q: %w", path, err)
		}
	}
	return nil
}

func checkStaged(stage string, paths []string) error {
	tree, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	for _, name := range paths {
		if err := workspace.CheckArtifact(tree, name, true); err != nil {
			return err
		}
	}
	return fs.WalkDir(tree.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") {
			return fmt.Errorf("unexpected Git metadata at %q", name)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			// Frameworks in .app bundles commonly contain relative links.
			// Resolve them inside the staging root before installing anything.
			if _, err := tree.Stat(name); err != nil {
				return fmt.Errorf("invalid artifact symlink %q: %w", name, err)
			}
		}
		return nil
	})
}

// Rename new trees and individual files in place. Merge existing directories
// without deleting unrelated local files.
func publish(root *os.Root, from, to string) error {
	existing, err := root.Lstat(to)
	if os.IsNotExist(err) || (err == nil && !existing.IsDir()) {
		return root.Rename(from, to)
	}
	if err != nil {
		return err
	}
	incoming, err := root.Lstat(from)
	if err != nil {
		return err
	}
	if !incoming.IsDir() {
		return fmt.Errorf("cannot replace directory %q with a file", to)
	}
	entries, err := fs.ReadDir(root.FS(), from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := publish(root, filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
