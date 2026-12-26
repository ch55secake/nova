package discovery

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Impact describes a metadata query, never a test command. A nil selection
// means retain the original suite; never turn unknown input into a green skip.
type Impact struct {
	Probe  []string
	Select func(data []byte, root string) []string
}

func Affected(argv, changed []string) *Impact {
	if len(changed) == 0 || len(changed) > MaxGroups {
		return nil
	}
	for _, file := range changed {
		if !fs.ValidPath(file) || file == "." {
			return nil
		}
	}
	args := argv
	if len(args) > 3 && slices.Equal(args[:3], []string{"nix", "develop", "-c"}) {
		args = args[3:]
	}
	if len(args) == 0 {
		return nil
	}
	var a *Impact
	switch {
	case len(args) >= 2 && args[0] == "go" && args[1] == "test":
		a = affectedGo(args, changed)
	case len(args) >= 2 && args[0] == "cargo" && args[1] == "test":
		a = affectedCargo(args, changed)
	case args[0] == "jest":
		a = affectedJest(args, changed)
	case args[0] == "pytest" || args[0] == "python" || args[0] == "python3":
		a = affectedPython(args, changed)
	}
	if a == nil || len(args) == len(argv) {
		return a
	}
	selectTests := a.Select
	a.Probe = slices.Concat(argv[:3], a.Probe)
	a.Select = func(data []byte, root string) []string {
		selected := selectTests(data, root)
		if len(selected) == 0 {
			return nil
		}
		return slices.Concat(argv[:3], selected)
	}
	return a
}

// Dependencies include imports used only from tests and dev/build dependencies.
func closure(seeds []string, reverse map[string][]string) map[string]bool {
	seen := map[string]bool{}
	for len(seeds) > 0 {
		id := seeds[0]
		seeds = seeds[1:]
		if !seen[id] {
			seen[id] = true
			seeds = append(seeds, reverse[id]...)
		}
	}
	return seen
}

func relative(root, dir string) string {
	if !path.IsAbs(root) || path.Clean(root) != root {
		return ""
	}
	if dir == root {
		return "."
	}
	rel, ok := strings.CutPrefix(dir, root+"/")
	if !ok || !fs.ValidPath(rel) {
		return ""
	}
	return rel
}

func affectedGo(args, changed []string) *Impact {
	a := goPackages(args)
	i := slices.Index(args, "./...")
	if a == nil || i < 0 || a.Probe[len(a.Probe)-1] != "./..." || slices.Contains(args[i+1:], "./...") {
		return nil
	}
	for _, file := range changed {
		if path.Ext(file) != ".go" {
			return nil
		}
	}
	probe := slices.Insert(a.Probe, len(a.Probe)-1, "-json=Dir,ImportPath,Module,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Imports,TestImports,XTestImports,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,Incomplete,Error")
	return &Impact{Probe: probe, Select: func(data []byte, root string) []string {
		owners, reverse := map[string][]string{}, map[string][]string{}
		var names []string
		seen := map[string]bool{}
		dec := json.NewDecoder(bytes.NewReader(data))
		for {
			var pkg struct {
				Dir, ImportPath string
				Module          struct {
					Main bool
					Dir  string
				}
				GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
				EmbedFiles, TestEmbedFiles, XTestEmbedFiles  []string
				Imports, TestImports, XTestImports           []string
				Incomplete                                   bool
				Error                                        *json.RawMessage
			}
			err := dec.Decode(&pkg)
			if err == io.EOF {
				break
			}
			id := pkg.ImportPath
			dir := relative(root, pkg.Dir)
			if err != nil || pkg.Error != nil || pkg.Incomplete || !pkg.Module.Main || pkg.Module.Dir != root || dir == "" ||
				!safeName.MatchString(id) || strings.Contains(id, "...") || slices.Contains([]string{"all", "cmd", "std"}, id) || seen[id] || len(names) >= MaxGroups {
				return nil
			}
			seen[id] = true
			names = append(names, id)
			for _, file := range slices.Concat(pkg.GoFiles, pkg.CgoFiles, pkg.TestGoFiles, pkg.XTestGoFiles, pkg.EmbedFiles, pkg.TestEmbedFiles, pkg.XTestEmbedFiles) {
				if !fs.ValidPath(file) {
					return nil
				}
				key := path.Join(dir, file)
				owners[key] = append(owners[key], id)
			}
			for _, dep := range slices.Concat(pkg.Imports, pkg.TestImports, pkg.XTestImports) {
				reverse[dep] = append(reverse[dep], id)
			}
		}
		var seeds []string
		for _, file := range changed {
			if len(owners[file]) == 0 {
				return nil
			}
			seeds = append(seeds, owners[file]...)
		}
		selected := closure(seeds, reverse)
		if len(selected) == len(names) {
			return nil
		}
		names = slices.DeleteFunc(names, func(id string) bool { return !selected[id] })
		return slices.Replace(slices.Clone(args), i, i+1, names...)
	}}
}

func affectedCargo(args, changed []string) *Impact {
	for _, file := range changed {
		if path.Ext(file) != ".rs" || path.Base(file) == "build.rs" {
			return nil
		}
	}
	if adapter := cargoTargets(args); adapter != nil {
		return affectedHarness(args, changed, adapter)
	}
	i := -1
	locked := false
	for j, arg := range args[2:] {
		if arg == "--" {
			break
		}
		switch arg {
		case "--workspace":
			if i >= 0 {
				return nil
			}
			i = j + 2
		case "--locked":
			locked = true
		case "--no-fail-fast", "--all-targets", "--tests", "--quiet":
		default:
			return nil
		}
	}
	if i < 0 || !locked {
		return nil
	}
	return &Impact{Probe: []string{"cargo", "metadata", "--locked", "--format-version", "1"}, Select: func(data []byte, root string) []string {
		var meta struct {
			Root     string   `json:"workspace_root"`
			Members  []string `json:"workspace_members"`
			Packages []struct {
				ID, Name string
				Manifest string `json:"manifest_path"`
			}
			Resolve struct {
				Nodes []struct {
					ID           string
					Dependencies []string
				}
			}
		}
		if json.Unmarshal(data, &meta) != nil || meta.Root != root || len(meta.Members) < 2 || len(meta.Members) > MaxGroups {
			return nil
		}
		reverse := map[string][]string{}
		nodes := map[string]bool{}
		for _, n := range meta.Resolve.Nodes {
			if n.ID == "" || nodes[n.ID] || n.Dependencies == nil {
				return nil
			}
			nodes[n.ID] = true
			for _, d := range n.Dependencies {
				reverse[d] = append(reverse[d], n.ID)
			}
		}
		for id := range reverse {
			if !nodes[id] {
				return nil
			}
		}
		dirs, names := map[string]string{}, map[string]string{}
		for _, p := range meta.Packages {
			if !slices.Contains(meta.Members, p.ID) {
				continue
			}
			dir := relative(root, path.Dir(p.Manifest))
			if !nodes[p.ID] || dir == "" || dirs[dir] != "" || !safeName.MatchString(p.Name) || strings.ContainsAny(p.Name, "/~") || names[p.ID] != "" {
				return nil
			}
			dirs[dir], names[p.ID] = p.ID, p.Name
		}
		if len(names) != len(meta.Members) {
			return nil
		}
		var seeds []string
		for _, file := range changed {
			dir := path.Dir(file)
			for dir != "." && dirs[dir] == "" {
				dir = path.Dir(dir)
			}
			id := dirs[dir]
			first, _, _ := strings.Cut(strings.TrimPrefix(file, dir+"/"), "/")
			if id == "" || !slices.Contains([]string{"src", "tests", "examples", "benches"}, first) {
				return nil
			}
			seeds = append(seeds, id)
		}
		selected := closure(seeds, reverse)
		var flags []string
		for _, id := range meta.Members {
			if selected[id] {
				flags = append(flags, "-p", names[id])
			}
		}
		if len(flags) == 0 || len(flags) == 2*len(names) {
			return nil
		}
		return slices.Replace(slices.Clone(args), i, i+1, flags...)
	}}
}

// An edit to a single integration harness can retain Cargo's native target
// selection. Module, fixture or library edits need the entire package.
func affectedHarness(args, changed []string, adapter *Adapter) *Impact {
	if len(changed) != 1 || path.Base(path.Dir(changed[0])) != "tests" {
		return nil
	}
	return &Impact{Probe: adapter.Probe, Select: func(data []byte, root string) []string {
		var m struct {
			Packages []struct {
				Name     string
				Manifest string `json:"manifest_path"`
				Targets  []struct {
					Name   string
					Source string `json:"src_path"`
				}
			}
		}
		if json.Unmarshal(data, &m) != nil {
			return nil
		}
		for _, p := range m.Packages {
			if p.Name != args[4] {
				continue
			}
			for _, t := range p.Targets {
				if relative(root, t.Source) != changed[0] || t.Source != path.Join(path.Dir(p.Manifest), "tests", t.Name+".rs") {
					continue
				}
				for _, group := range adapter.Groups(data) {
					if group.ID == "cargo:"+p.Name+":test:"+t.Name {
						return group.Argv
					}
				}
			}
		}
		return nil
	}}
}
