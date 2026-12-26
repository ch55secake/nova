package workspace

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// Changes compares the exact frozen bytes that will be sent, including new
// files. A second diff of the live checkout could miss an edit reverted after
// freezing. Deletions (including renames) can remove edges from today's graph.
func (p *Project) Changes(ctx context.Context, base string) ([]string, error) {
	m := p.Source
	if !m.Git || m.Dir != "." || m.Snapshot == "" || m.Head == "" {
		return nil, fmt.Errorf("affected selection requires a frozen Git project root")
	}
	if prefix, err := git(ctx, p.Root, "rev-parse", "--show-prefix"); err != nil || prefix != "" {
		return nil, fmt.Errorf("nested or unknown Git project")
	}
	if base == "HEAD" {
		base = m.Head
	}
	rev, err := git(ctx, p.Root, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return nil, err
	}
	list, err := git(ctx, p.Root, "ls-tree", "-rz", rev)
	if err != nil {
		return nil, err
	}
	type blob struct{ mode, id string }
	old := map[string]blob{}
	for line := range strings.SplitSeq(strings.TrimSuffix(list, "\x00"), "\x00") {
		if line == "" {
			continue
		}
		header, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("unsupported Git tree entry")
		}
		old[name] = blob{fields[0], fields[2]}
	}
	tree, err := os.OpenRoot(m.Snapshot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tree.Close() }()
	var changed []string
	for _, name := range m.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := tree.Lstat(name)
		if err != nil {
			return nil, err
		}
		want := old[name]
		delete(old, name)
		mode := "100644"
		if info.Mode()&os.ModeSymlink != 0 {
			mode = "120000"
		} else if info.Mode()&0111 != 0 {
			mode = "100755"
		}
		if want.mode != "" && want.mode != mode {
			return nil, fmt.Errorf("file type or mode changed: %q", name)
		}
		h := sha1.New() // Git's default blob object format.
		if len(rev) == 64 {
			h = sha256.New()
		}
		_, _ = fmt.Fprintf(h, "blob %d\x00", info.Size())
		if info.Mode().IsRegular() {
			f, err := tree.Open(name)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(h, f)
			_ = f.Close()
			if err != nil {
				return nil, err
			}
		} else if info.Mode()&os.ModeSymlink != 0 {
			target, err := tree.Readlink(name)
			if err != nil {
				return nil, err
			}
			_, _ = io.WriteString(h, target)
		} else {
			return nil, fmt.Errorf("unsupported file %q", name)
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != want.id {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("link changed: %q", name)
			}
			changed = append(changed, name)
		}
	}
	if len(old) > 0 {
		return nil, fmt.Errorf("deleted, renamed or excluded base files")
	}
	slices.Sort(changed)
	return changed, nil
}
