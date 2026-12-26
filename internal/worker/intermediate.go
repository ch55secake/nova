package worker

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ch55secake/nova/internal/workspace"
)

// Only direct consumers receive these names, and only after the producer
// succeeds. Each consumer gets its own copy, including when siblings overlap.
func graphLinks(ctx context.Context, root string, graph *workspace.GraphSnapshot, save bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	stage := filepath.Join(home, graph.Stage())
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	names := graph.Take
	if save {
		names = graph.Give
		if err := os.MkdirAll(stage, 0700); err != nil {
			return err
		}
	}
	for _, name := range names {
		if err := workspace.CheckArtifact(tree, name, save); err != nil {
			return err
		}
		path := filepath.Join(root, name)
		item := filepath.Join(stage, fmt.Sprintf("%x", sha256.Sum256([]byte(name))))
		if save {
			sum, err := treeDigest(ctx, path)
			if err != nil {
				return err
			}
			if err := copyTree(ctx, path, item); err != nil {
				return err
			}
			if err := os.WriteFile(item+".sum", sum, 0600); err != nil {
				return err
			}
			continue
		}
		want, err := os.ReadFile(item + ".sum")
		if err != nil {
			return err
		}
		if err := tree.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return err
		}
		if err := copyTree(ctx, item, path); err != nil {
			return err
		}
		got, err := treeDigest(ctx, path)
		if err != nil {
			return err
		}
		if string(got) != string(want) {
			return fmt.Errorf("checksum mismatch for %q", name)
		}
	}
	return nil
}

func treeDigest(ctx context.Context, root string) ([]byte, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") || !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported intermediate entry %q", rel)
		}
		_, _ = fmt.Fprintf(h, "%q:", rel)
		if entry.IsDir() {
			_, _ = io.WriteString(h, "dir\n")
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%o:%d:", info.Mode().Perm(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(h, f)
		return err
	})
	return h.Sum(nil), err
}
