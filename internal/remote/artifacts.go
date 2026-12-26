package remote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/delta"
	"github.com/ch55secake/nova/internal/workspace"
)

// Concurrent builds may target the same local bundle, even from different
// builders. Protect the rsync link source and the whole multi-file install.
func lockDestination(ctx context.Context, root *os.Root) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = dir.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = dir.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *session) retrieveInto(ctx context.Context, run *build.Run, dest string, file *delta.File) error {
	paths := s.req.Artifacts
	local, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("open artifact destination: %w", err)
	}
	defer func() { _ = local.Close() }()
	lock, err := lockDestination(ctx, local)
	if err != nil {
		return fmt.Errorf("lock artifact destination: %w", err)
	}
	defer func() { _ = lock.Close() }()
	for _, path := range paths {
		if err := workspace.CheckArtifact(local, path, false); err != nil {
			return fmt.Errorf("local artifact %q: %w", path, err)
		}
	}

	// Stage on the destination filesystem so interrupted transfers never
	// truncate an existing binary.
	stage, err := os.MkdirTemp(dest, ".nova-artifacts-")
	if err != nil {
		return fmt.Errorf("stage artifacts: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	tree, err := os.OpenRoot(stage)
	if err != nil {
		return fmt.Errorf("open staged artifacts: %w", err)
	}
	defer func() { _ = tree.Close() }()
	if file != nil {
		if len(paths) != 1 {
			return fmt.Errorf("unexpected single-file transfer from %s", s.Host)
		}
		err = s.fetchFile(ctx, local, tree, paths[0], file, &run.Download)
	} else {
		// Only the workspace ID enters the SSH command. Reuse unchanged
		// files from the parent of the staging directory by checksum.
		cmd := exec.CommandContext(ctx, "rsync", "-rltpc", "--stats", "--link-dest=..", "--from0", "--files-from=-",
			"-e", s.rsyncSSH(), s.Host+":"+s.req.Source.Path()+"/", stage+"/")
		cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
		cmd.Stderr = s.Stderr
		err = transfer(cmd, &run.Download)
	}
	if err != nil {
		return fmt.Errorf("retrieve artifacts from %s: %w", s.Host, err)
	}
	sizes := make(map[string]int64, len(paths))
	for _, path := range paths {
		size, err := checkStaged(tree, path)
		if err != nil {
			return fmt.Errorf("verify artifacts: %w", err)
		}
		if s.VerifyArtifact != nil {
			if err := s.VerifyArtifact(tree, path); err != nil {
				return fmt.Errorf("verify artifact %q: %w", path, err)
			}
		}
		sizes[path] = size
	}
	if err := installArtifacts(ctx, local, stage, paths); err != nil {
		return err
	}
	for _, path := range paths {
		run.Artifacts = append(run.Artifacts, build.Artifact{Path: path, Size: sizes[path]})
	}
	return nil
}

// PublishGraph installs only declared outputs from a private staging directory
// inside the checkout, after the entire graph succeeds.
func PublishGraph(ctx context.Context, root, stage string, paths []string) error {
	local, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = local.Close() }()
	lock, err := lockDestination(ctx, local)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	for _, path := range paths {
		if err := workspace.CheckArtifact(local, path, false); err != nil {
			return err
		}
	}
	return installArtifacts(ctx, local, stage, paths)
}

func installArtifacts(ctx context.Context, local *os.Root, stage string, paths []string) error {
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

func checkStaged(tree *os.Root, path string) (int64, error) {
	if err := workspace.CheckArtifact(tree, path, true); err != nil {
		return 0, err
	}
	var size int64
	err := fs.WalkDir(tree.FS(), path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") {
			return fmt.Errorf("unexpected Git metadata at %q", name)
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			size += info.Size()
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
	return size, err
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
