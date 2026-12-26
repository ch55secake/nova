package worker

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ch55secake/nova/internal/workspace"
)

const graphMarker = "graph-ready"

// Snapshot writers and eviction use the same replica-zero lock. Never
// hold it while a workload runs, including a command waiting on a peer.
func lockSnapshot(ctx context.Context, dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for {
		lock, err := tryLock(filepath.Join(dir, "0.lock"))
		if lock != nil || err != nil {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Only Nova writes this replica. A failed transfer must invalidate the
// token before changing either the contents or the working Git index.
func prepareSnapshot(ctx context.Context, base string, src workspace.Manifest) (Ready, error) {
	marker := filepath.Join(filepath.Dir(base), graphMarker)
	token, err := os.ReadFile(marker)
	if err == nil && string(token) == src.Graph.Token {
		return Ready{GraphHit: true}, nil
	}
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		return Ready{}, err
	}
	src.Files = src.Files[:src.Graph.Count]
	ready, err := prepare(ctx, base, src)
	if err == nil {
		now := time.Now()
		_ = os.Chtimes(filepath.Join(filepath.Dir(base), "files.json"), now, now)
	}
	return ready, err
}

// A task may already contain its declared dependency outputs. Those never
// overlap the frozen source. Never hard-link mutable files, even in .git.
func copyTree(ctx context.Context, src, dst string) error {
	if runtime.GOOS == "darwin" && ctx.Err() == nil && cloneFile(src, dst) == nil {
		return nil
	}
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		name := filepath.Join(dst, rel)
		switch {
		case entry.IsDir():
			if err := os.Mkdir(name, 0700); os.IsExist(err) {
				if st, statErr := os.Lstat(name); statErr == nil && st.IsDir() {
					return nil
				}
				return err
			} else {
				return err
			}
		case entry.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, name)
		case entry.Type().IsRegular():
			return copyPrivate(path, name)
		default:
			return fmt.Errorf("unsupported snapshot entry %q", rel)
		}
	})
}

func copyPrivate(src, dst string) error {
	if err := cloneFile(src, dst); err == nil {
		return nil
	} else if os.IsExist(err) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(info.Mode().Perm())
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
