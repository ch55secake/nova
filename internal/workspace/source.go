package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

// Manifest is the source inventory for one invocation. Only the opaque ID,
// never the client's absolute paths, is used to name remote directories.
type Manifest struct {
	Graph       *GraphSnapshot `json:"graph,omitempty"`
	Snapshot    string         `json:"-"` // private graph file tree; Git objects still come from the checkout
	Disposable  bool           `json:"disposable,omitempty"`
	CacheProbe  string         `json:"cache_probe,omitempty"`
	ID          string         `json:"id"`
	Dir         string         `json:"dir"`
	Git         bool           `json:"git"`
	Head        string         `json:"head,omitempty"`
	Sccache     bool           `json:"sccache,omitempty"`
	AutoSccache bool           `json:"auto_sccache,omitempty"`
	CargoSeed   string         `json:"cargo_seed,omitempty"` // opaque scope shared by linked worktrees
	Files       []string       `json:"-"`                    // sent only after choosing a builder
	Index       *string        `json:"-"`                    // nil uses HEAD; empty means an empty index
	Blobs       []string       `json:"-"`                    // staged objects absent from the HEAD transfer
}

// A graph has one stable transfer destination per worktree and a fresh
// token per frozen inventory. Direct dependency outputs follow the prefix.
type GraphSnapshot struct {
	Base  string
	Token string
	Count int
	Give  []string `json:"-"`
	Take  []string `json:"-"`
}

func (g GraphSnapshot) Stage() string {
	return fmt.Sprintf(".nova/graph-stage/%x", sha256.Sum256([]byte(g.Token)))
}

func (g GraphSnapshot) Path() string {
	return Manifest{ID: g.Base}.Path()
}

func (m Manifest) Path() string {
	if m.Disposable {
		return ".nova/disposable/" + m.ID + "/src"
	}
	return ".nova/workspaces/" + m.ID + "/src"
}

// Replica zero keeps the original workspace and caches. Both ends derive
// transfer paths from the local ID and a number, never a remote shell path.
func (m Manifest) Replica(index int) Manifest {
	if index != 0 {
		m.ID = fmt.Sprintf("%s-%d", m.ID, index)
	}
	return m
}

type Requirements struct {
	Platform string
	Tools    []string
}

func (r Requirements) With(platform string, tools []string) (Requirements, error) {
	if platform != "" {
		if r.Platform != "" && r.Platform != platform {
			return r, fmt.Errorf("requested platform %s conflicts with project requirement %s", platform, r.Platform)
		}
		r.Platform = platform
	}
	r.Tools = append(slices.Clone(r.Tools), tools...)
	return r, nil
}

type Project struct {
	Autoscaling    struct{ Enabled *bool }
	Requirements   Requirements
	Root           string   `toml:"-"`
	RepositoryID   string   `toml:"-"`
	RepositoryName string   `toml:"-"`
	Source         Manifest `toml:"-"`
	Branch         string   `toml:"-"`
	Dirty          bool     `toml:"-"`
	Sync           struct{ Exclude []string }
	Cache          struct {
		Sccache   *bool
		CargoSeed *bool `toml:"cargo_seed"`
	}
	Artifacts []struct {
		Command []string
		Paths   []string
	}
}

// Inspect reads only the project configuration, without inventorying files
// or snapshotting the Git index.
func Inspect(cwd string) (*Project, error) {
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, err
	}
	root, isGit, err := projectRoot(cwd)
	if err != nil {
		return nil, err
	}
	project := &Project{Root: root}
	data, err := os.ReadFile(filepath.Join(root, "nova.toml"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := toml.Unmarshal(data, project); err != nil {
		return nil, fmt.Errorf("parse nova.toml: %w", err)
	}
	m := &project.Source
	m.Sccache = project.Cache.Sccache != nil && *project.Cache.Sccache
	m.Dir, err = filepath.Rel(root, cwd)
	if err != nil {
		return nil, err
	}
	m.Git = isGit
	return project, nil
}

func Scan(ctx context.Context, cwd string) (*Project, error) {
	project, err := Inspect(cwd)
	if err != nil {
		return nil, err
	}
	return project.Inventory(ctx)
}

// Inventory completes a freshly inspected project. The caller can begin
// a read-only worker handshake after validating the project requirements.
func (project *Project) Inventory(ctx context.Context) (*Project, error) {
	root, m := project.Root, &project.Source
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	repository := root
	if m.Git {
		repository, err = git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return nil, err
		}
		// If identity is unavailable, skip optional exports rather than failing the build.
		project.RepositoryID, _ = directoryID(repository)
		project.RepositoryName = repositoryName(repository)
		// Read the revision and working state together without refreshing
		// the index on disk or walking the upstream commit history.
		status, err := git(ctx, root, "--no-optional-locks", "status", "--porcelain=v2", "-z",
			"--branch", "--no-ahead-behind", "--no-renames", "--untracked-files=normal", "--", ".")
		if err != nil {
			return nil, err
		}
		staged := false
		for record := range strings.SplitSeq(status, "\x00") {
			if head, ok := strings.CutPrefix(record, "# branch.oid "); ok && head != "(initial)" {
				m.Head = head
			}
			if branch, ok := strings.CutPrefix(record, "# branch.head "); ok && branch != "(detached)" {
				project.Branch = branch
			}
			if record != "" && !strings.HasPrefix(record, "# ") {
				project.Dirty = true
				// Porcelain v2: X in "1 XY" is the index status. A
				// rename is reported as a deletion and an addition.
				if strings.HasPrefix(record, "u ") || (strings.HasPrefix(record, "1 ") && record[2] != '.') {
					staged = true
					break
				}
			}
		}
		if _, err := os.Stat(filepath.Join(root, ".git")); staged || os.IsNotExist(err) {
			if err := m.snapshotIndex(ctx, root, project.Sync.Exclude); err != nil {
				return nil, err
			}
		}
		paths, err := git(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ".")
		if err != nil {
			return nil, err
		}
		m.Files, err = gitFiles(ctx, root, paths, project.Sync.Exclude)
		if err != nil {
			return nil, err
		}
	} else {
		m.Files, err = files(ctx, root, project.Sync.Exclude)
	}
	key := fmt.Sprintf("%s\x00%d\x00%s\x00%s", host, os.Getuid(), repository, root)
	m.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	return project, err
}

// CargoSeedScope identifies linked worktrees on this client, independently of
// their workspace IDs. Nested projects may have unrelated target directories.
func (p *Project) CargoSeedScope() string {
	if p.RepositoryID == "" || p.Source.Head == "" {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(p.Root, ".git")); err != nil {
		return ""
	}
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	group := fmt.Sprintf("%s\x00%d\x00%s", host, os.Getuid(), p.RepositoryID)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(group)))
}

func projectRoot(cwd string) (string, bool, error) {
	var project string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if project == "" {
			if _, err := os.Stat(filepath.Join(dir, "nova.toml")); err == nil {
				project = dir
			} else if !os.IsNotExist(err) {
				return "", false, err
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			if project == "" {
				project = dir
			}
			return project, true, nil
		} else if !os.IsNotExist(err) {
			return "", false, err
		}
		if dir == filepath.Dir(dir) {
			if project == "" {
				home, _ := os.UserHomeDir()
				homeInfo, _ := os.Stat(home)
				here, err := os.Stat(cwd)
				if err != nil {
					return "", false, err
				}
				if cwd == dir || os.SameFile(here, homeInfo) {
					return "", false, fmt.Errorf("select a project directory before syncing %s", cwd)
				}
				project = cwd
			}
			return project, false, nil
		}
	}
}

func git(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func exclusionPatterns(exclude []string) []string {
	return append([]string{".git", ".nova", ".nova-artifacts-*/", ".ssh", ".DS_Store", ".env", ".env.*", "target/", "node_modules/"}, exclude...)
}

func excluded(path string, dir bool, patterns []string) (bool, error) {
	base := filepath.Base(path)
	for _, pattern := range patterns {
		if strings.HasSuffix(pattern, "/") && !dir {
			continue
		}
		pattern = strings.TrimSuffix(pattern, "/")
		name := base
		if strings.Contains(pattern, "/") {
			name = path
		}
		matched, err := filepath.Match(strings.TrimPrefix(pattern, "/"), name)
		if err != nil {
			return false, fmt.Errorf("invalid sync.exclude pattern %q: %w", pattern, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

// Git already enumerated the worktree. Check only listed names and their
// parents, once each. A tracked directory replaced by a file or symlink
// contributes that entry, never its old children or the link's target.
func gitFiles(ctx context.Context, root, listing string, exclude []string) ([]string, error) {
	patterns := exclusionPatterns(exclude)
	dirs := map[string]bool{".": true}
	var paths []string
	var visit func(string) (bool, error)
	visit = func(name string) (bool, error) {
		if dir, seen := dirs[name]; seen {
			return dir, nil
		}
		dirs[name] = false
		if ok, err := visit(filepath.Dir(name)); !ok || err != nil {
			return false, err
		}
		st, err := os.Lstat(filepath.Join(root, name))
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if skip, err := excluded(name, st.IsDir(), patterns); skip || err != nil {
			return false, err
		}
		if st.IsDir() {
			dirs[name] = true
			return true, nil
		}
		if st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
			paths = append(paths, name)
		}
		return false, nil
	}
	for name := range strings.SplitSeq(listing, "\x00") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if !fs.ValidPath(name) {
			return nil, fmt.Errorf("unsupported Git path %q", name)
		}
		if _, err := visit(name); err != nil {
			return nil, err
		}
	}
	slices.Sort(paths)
	return paths, nil
}

func files(ctx context.Context, root string, exclude []string) ([]string, error) {
	patterns := exclusionPatterns(exclude)
	var paths []string
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		skip, err := excluded(path, entry.IsDir(), patterns)
		if err != nil {
			return err
		}
		if skip && entry.IsDir() {
			return fs.SkipDir
		}
		if !skip && (entry.Type().IsRegular() || entry.Type()&os.ModeSymlink != 0) {
			if !utf8.ValidString(path) {
				return fmt.Errorf("unsupported non-UTF-8 path %q", path)
			}
			paths = append(paths, path)
		}
		return nil
	})
	return paths, err
}
