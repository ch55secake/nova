package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/workspace"
)

// A trusted, administrator-installed helper attests to the inputs the
// generic worker cannot infer. Never stream its output or persist its values.
type identity struct {
	Toolchain, Target, Flags, Environment, Dependencies string
}

func probeIdentity(ctx context.Context, base *exec.Cmd, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Dir, cmd.Env = base.Dir, base.Env
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &limitedProbe{&out}
	var id identity
	dec := json.NewDecoder(&out)
	dec.DisallowUnknownFields()
	if cmd.Run() != nil || dec.Decode(&id) != nil || dec.Decode(new(any)) != io.EOF {
		return ""
	}
	for _, field := range []string{id.Toolchain, id.Target, id.Flags, id.Environment, id.Dependencies} {
		if strings.TrimSpace(field) == "" {
			return ""
		}
	}
	data, _ := json.Marshal(id)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

type limitedProbe struct{ out *bytes.Buffer }

func (p limitedProbe) Write(b []byte) (int, error) {
	if p.out.Len()+len(b) > 16384 {
		return 0, io.ErrShortWrite
	}
	return p.out.Write(b)
}

func lookupShared(ctx context.Context, base *exec.Cmd, root string, req Request, event *Event) *artifactCache {
	start := time.Now()
	stats := &build.SharedResult{Status: "bypass"}
	event.Shared = stats
	defer func() { stats.Lookup = time.Since(start) }()
	s := req.Shared
	if !req.Source.Disposable || len(req.Artifacts) != 1 || slices.Contains(req.Source.Files, req.Artifacts[0]) || req.Profile {
		return nil
	}
	version := probeIdentity(ctx, base, s.Identity)
	if version == "" {
		return nil
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	c := &artifactCache{
		tree: tree, path: req.Artifacts[0], dir: filepath.Join(s.Path, "nova-v1-"+s.Namespace),
		limit: s.EntryMiB << 20, budget: s.MaxMiB << 20, stats: stats,
	}
	c.action, err = c.key(req, runtime.GOOS+"/"+runtime.GOARCH, version)
	if err != nil || workspace.CheckArtifact(tree, c.path, false) != nil {
		_ = tree.Close()
		return nil
	}
	hit := c.loadShared()
	event.CacheHit = &hit
	stats.Status = "miss"
	if hit {
		stats.Status = "hit"
	}
	return c
}

// Each entry has one atomic directory name binding both the action and
// output digest. Readers can safely finish on an open inode during eviction.
var sharedName = regexp.MustCompile(`^[0-9a-f]{64}-[0-9a-f]{64}$`)

func (c *artifactCache) private() bool {
	info, err := os.Lstat(c.dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0
}

func (c *artifactCache) loadShared() bool {
	if !c.private() {
		return false
	}
	items, err := os.ReadDir(c.dir)
	if err != nil {
		return false
	}
	for _, item := range items {
		name := item.Name()
		if !strings.HasPrefix(name, c.action+"-") || !sharedName.MatchString(name) || !item.Type().IsRegular() {
			continue
		}
		src, err := os.Open(filepath.Join(c.dir, name))
		if err != nil {
			return false
		}
		tmp, digest, err := stageBounded(c.tree.Name(), src, c.action, c.limit, &c.stats.Read)
		_ = src.Close()
		if err != nil {
			return false
		}
		defer func() { _ = os.Remove(tmp) }()
		return name == c.action+"-"+digest && c.tree.MkdirAll(filepath.Dir(c.path), 0755) == nil && c.tree.Rename(filepath.Base(tmp), c.path) == nil
	}
	return false
}

func (c *artifactCache) publish() {
	start := time.Now()
	defer func() { c.stats.Publish = time.Since(start) }()
	src, err := c.tree.Open(c.path)
	if err != nil {
		return
	}
	defer func() { _ = src.Close() }()
	st, err := src.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > c.limit {
		return
	}
	// Never create a missing mount. A competing writer may win; cache
	// availability must not determine the result of a successful command.
	if !c.private() {
		return
	}
	lock, err := tryLock(filepath.Join(c.dir, "writer.lock"))
	if err != nil || lock == nil {
		return
	}
	defer func() { _ = lock.Close() }()
	if !c.makeRoom(st.Size()) {
		return
	}
	tmp, digest, err := stageBounded(c.dir, src, c.action, c.limit, &c.stats.Written)
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(tmp) }()
	c.stats.Published = os.Rename(tmp, filepath.Join(c.dir, c.action+"-"+digest)) == nil
}

// Only the writer holds the namespace lock. Clean up interrupted writes
// and cap the number of entries as well as their combined payload bytes.
func (c *artifactCache) makeRoom(size int64) bool {
	items, err := os.ReadDir(c.dir)
	if err != nil {
		return false
	}
	var entries []os.FileInfo
	for _, item := range items {
		name := item.Name()
		if strings.HasPrefix(name, ".nova-cache-") || sharedName.MatchString(name) && strings.HasPrefix(name, c.action+"-") {
			if os.Remove(filepath.Join(c.dir, name)) != nil {
				return false
			}
		} else if sharedName.MatchString(name) {
			info, err := item.Info()
			if err != nil {
				return false
			}
			entries = append(entries, info)
			size += info.Size()
		}
	}
	slices.SortFunc(entries, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for len(entries) >= 1024 || size > c.budget {
		if len(entries) == 0 || os.Remove(filepath.Join(c.dir, entries[0].Name())) != nil {
			return false
		}
		size -= entries[0].Size()
		entries = entries[1:]
	}
	return true
}
