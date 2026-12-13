package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ls-files --stage is also the input format for update-index --index-info.
// Send project-relative entries, never the machine-specific .git/index file.
func (m *Manifest) snapshotIndex(ctx context.Context, root string, exclude []string) error {
	changed, err := git(ctx, root, "diff", "--cached", "--name-only", "--relative", "--no-renames", "-z", "--", ".")
	if err != nil {
		return err
	}
	staged := make(map[string]bool)
	for path := range strings.SplitSeq(changed, "\x00") {
		staged[path] = true
	}
	entries, err := git(ctx, root, "ls-files", "--stage", "-z", "--", ".")
	if err != nil {
		return err
	}
	rules := exclusionPatterns(exclude)
	var index strings.Builder
entriesLoop:
	for entry := range strings.SplitSeq(entries, "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || !utf8.ValidString(path) {
			return fmt.Errorf("invalid Git index entry %q", entry)
		}
		// A staged file may no longer exist on disk, so check its parents
		// independently of the working-tree walk.
		for p := path; p != "."; p = filepath.Dir(p) {
			skip, err := excluded(p, p != path, rules)
			if err != nil {
				return err
			}
			if skip {
				continue entriesLoop
			}
		}
		index.WriteString(entry)
		index.WriteByte(0)
		if fields[0] != "160000" && (staged[path] || fields[2] != "0") {
			m.Blobs = append(m.Blobs, fields[1])
		}
	}
	snapshot := index.String()
	m.Index = &snapshot
	return nil
}
