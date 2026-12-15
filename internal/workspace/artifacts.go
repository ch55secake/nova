package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// RelativeOutput converts a compiler's cwd-relative output using the same
// project boundary as Scan, including nested nova.toml files.
func RelativeOutput(cwd, output string) (string, error) {
	if err := checkPath(output); err != nil {
		return "", err
	}
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	root, _, err := projectRoot(cwd)
	if err != nil {
		return "", err
	}
	return filepath.Rel(root, filepath.Join(cwd, output))
}

// Outputs matches complete argument vectors, independent of upload exclusions.
func (p *Project) Outputs(argv, override []string, skip bool) ([]string, error) {
	if skip {
		return nil, nil
	}
	paths := override
	if len(paths) == 0 {
		for _, rule := range p.Artifacts {
			if slices.Equal(rule.Command, argv) {
				paths = append(paths, rule.Paths...)
			}
		}
	}
	var outputs []string
	for _, path := range paths {
		name := filepath.Clean(path)
		if err := checkPath(path); err != nil {
			return nil, err
		}
		if slices.Contains(outputs, name) {
			continue
		}
		for _, other := range outputs {
			if strings.HasPrefix(name, other+"/") || strings.HasPrefix(other, name+"/") {
				return nil, fmt.Errorf("overlapping artifact paths %q and %q", name, other)
			}
		}
		outputs = append(outputs, name)
	}
	return outputs, nil
}

func checkPath(path string) error {
	if !filepath.IsLocal(path) || filepath.Clean(path) == "." || strings.ContainsRune(path, 0) || !utf8.ValidString(path) {
		return fmt.Errorf("expected a project-relative artifact path, got %q", path)
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return fmt.Errorf("invalid artifact path %q", path)
		}
	}
	return nil
}

// CheckArtifact refuses symlink components before passing a path to rsync.
// The output may not yet exist at the destination.
func CheckArtifact(root *os.Root, name string, required bool) error {
	if err := checkPath(name); err != nil {
		return err
	}
	path := ""
	for part := range strings.SplitSeq(name, "/") {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if !required && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && (path != name || !info.Mode().IsRegular()) {
			return fmt.Errorf("expected a file or directory at %q, got %s", path, info.Mode())
		}
	}
	return nil
}
