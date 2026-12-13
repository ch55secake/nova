package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/ch55secake/nova/internal/workspace"
)

type artifactCache struct {
	tree              *os.Root
	dir, action, path string
}

// Hash the exact synced inventory, not generated files or the replica ID.
func openCache(root string, req Request, platform, version string) (*artifactCache, error) {
	if len(req.Artifacts) != 1 || slices.Contains(req.Source.Files, req.Artifacts[0]) {
		return nil, fmt.Errorf("expected one output outside the source inventory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".nova", "artifacts-v1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	c := &artifactCache{tree: tree, dir: dir, path: req.Artifacts[0]}
	key, err := c.key(req, platform, version)
	if err != nil {
		_ = tree.Close()
		return nil, err
	}
	c.action = filepath.Join(dir, "action-"+key)
	return c, nil
}

func (c *artifactCache) key(req Request, platform, version string) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	m := req.Source
	if err := enc.Encode([]any{platform, version, m.CacheProbe, req.Argv, c.path, m.Dir, m.Git, m.Head, m.Index, m.Sccache}); err != nil {
		return "", err
	}
	for _, path := range m.Files {
		info, err := c.tree.Lstat(path)
		if err != nil {
			return "", err
		}
		var digest [32]byte
		switch {
		case info.Mode().IsRegular():
			f, err := c.tree.Open(path)
			if err != nil {
				return "", err
			}
			hash := sha256.New()
			_, err = io.Copy(hash, f)
			_ = f.Close()
			if err != nil {
				return "", err
			}
			copy(digest[:], hash.Sum(nil))
		case info.Mode()&os.ModeSymlink != 0:
			link, err := c.tree.Readlink(path)
			if err != nil {
				return "", err
			}
			digest = sha256.Sum256([]byte(link))
		default:
			return "", fmt.Errorf("unsupported input %q", path)
		}
		if err := enc.Encode([]any{path, info.Mode(), digest}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Never hard-link mutable workspace outputs into the cache. Include permissions
// in the digest and verify the staged copy before replacing an existing file.
func stageCopy(dir string, src *os.File) (string, string, error) {
	info, err := src.Stat()
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("artifact cache requires a regular file")
	}
	f, err := os.CreateTemp(dir, ".nova-cache-*")
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%o:", info.Mode().Perm())
	_, err = io.Copy(io.MultiWriter(f, h), src)
	if err == nil {
		err = f.Chmod(info.Mode().Perm())
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", "", err
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

func (c *artifactCache) save() error {
	src, err := c.tree.Open(c.path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	tmp, digest, err := stageCopy(c.dir, src)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Rename(tmp, filepath.Join(c.dir, digest)); err != nil {
		return err
	}
	index, err := os.CreateTemp(c.dir, ".action-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(index.Name()) }()
	_, err = index.WriteString(digest)
	if closeErr := index.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(index.Name(), c.action)
}

func (c *artifactCache) restore() (bool, error) {
	data, err := os.ReadFile(c.action)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	digest := string(data)
	if _, err := hex.DecodeString(digest); err != nil || len(digest) != 64 {
		return false, nil
	}
	src, err := os.Open(filepath.Join(c.dir, digest))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = src.Close() }()
	if err := workspace.CheckArtifact(c.tree, c.path, false); err != nil {
		return false, err
	}
	tmp, actual, err := stageCopy(c.tree.Name(), src)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp) }()
	if actual != digest {
		return false, nil
	}
	if err := c.tree.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
		return false, err
	}
	if err := c.tree.Rename(filepath.Base(tmp), c.path); err != nil {
		return false, err
	}
	return true, nil
}
