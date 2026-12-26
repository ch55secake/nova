package discovery

import (
	_ "embed"
	"encoding/json"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Ask Jest's resolver instead of approximating TypeScript imports, aliases
// or transforms. With multiple inputs an empty result for one of them would
// be indistinguishable from a complete answer for the others.
func affectedJest(args, changed []string) *Impact {
	if len(changed) != 1 {
		return nil
	}
	file := changed[0]
	if !safeName.MatchString(file) || !slices.Contains([]string{".ts", ".tsx"}, path.Ext(file)) ||
		strings.HasSuffix(file, ".d.ts") || strings.Contains(file, ".config.") ||
		strings.Contains(strings.ToLower(file), "setup") || strings.Contains(file, "__mocks__/") {
		return nil
	}
	for _, arg := range args[1:] {
		switch arg {
		case "--ci", "--runInBand", "--silent", "--verbose", "--no-cache":
		default:
			return nil
		}
	}
	probe := append(slices.Clone(args), "--listTests", "--json", "--findRelatedTests", file)
	return &Impact{Probe: probe, Select: func(data []byte, root string) []string {
		var tests []string
		if json.Unmarshal(data, &tests) != nil || len(tests) == 0 || len(tests) > MaxGroups {
			return nil
		}
		seen := map[string]bool{}
		for i, name := range tests {
			file := relative(root, name)
			if !safeName.MatchString(file) || seen[file] || !slices.Contains([]string{".ts", ".tsx", ".js", ".jsx"}, path.Ext(file)) {
				return nil
			}
			tests[i], seen[file] = file, true
		}
		slices.Sort(tests)
		return slices.Concat(args, []string{"--runTestsByPath"}, tests)
	}}
}

//go:embed imports.py
var pythonImports string

func affectedPython(args, changed []string) *Impact {
	// A combined result could hide a second edit with no known consumers.
	if len(changed) != 1 || path.Ext(changed[0]) != ".py" || sharedPython(changed[0]) {
		return nil
	}
	python, runner, flags := "python3", args[0], args[1:]
	if runner != "pytest" {
		if len(args) < 3 || args[1] != "-m" {
			return nil
		}
		python, runner, flags = args[0], args[2], args[3:]
	}
	dir, pattern := ".", ""
	switch runner {
	case "pytest":
		for _, arg := range flags {
			switch arg {
			case "-v", "-q", "-x", "-s":
			case "tests":
				if dir != "." {
					return nil
				}
				dir = arg
			default:
				return nil
			}
		}
	case "unittest":
		if len(flags) != 5 || flags[0] != "discover" || flags[1] != "-s" || flags[3] != "-p" ||
			!fs.ValidPath(flags[2]) || !slices.Contains([]string{"test*.py", "test_*.py", "*_test.py"}, flags[4]) {
			return nil
		}
		dir, pattern = flags[2], flags[4]
	default:
		return nil
	}
	probe := []string{python, "-I", "-S", "-c", pythonImports, runner}
	return &Impact{Probe: probe, Select: func(data []byte, _ string) []string {
		var files map[string][]string
		if json.Unmarshal(data, &files) != nil || len(files) == 0 || len(files) > MaxGroups {
			return nil
		}
		if files[changed[0]] == nil {
			return nil
		}
		// Resolve each imported component conservatively: e.g. from .foo
		// import bar can involve foo.py, foo/__init__.py and foo/bar.py.
		reverse := map[string][]string{}
		for file, imports := range files {
			if !fs.ValidPath(file) || path.Ext(file) != ".py" || imports == nil {
				return nil
			}
			module := strings.TrimSuffix(path.Base(file), ".py")
			if module == "__init__" {
				module = path.Base(path.Dir(file))
			}
			reverse[file] = []string{module}
			for _, name := range imports {
				if name == "" || strings.ContainsAny(name, "./") {
					return nil
				}
				reverse[name] = append(reverse[name], file)
			}
		}
		selected := closure(slices.Clone(changed), reverse)
		var tests []string
		total := 0
		for file := range files {
			if selected[file] && sharedPython(file) {
				return nil
			}
			if dir != "." && !strings.HasPrefix(file, dir+"/") {
				continue
			}
			name := path.Base(file)
			if pattern != "" {
				if ok, _ := path.Match(pattern, name); !ok {
					continue
				}
			} else if !strings.HasPrefix(name, "test_") && !strings.HasSuffix(name, "_test.py") {
				continue
			}
			total++
			if selected[file] {
				if !safeName.MatchString(file) {
					return nil
				}
				tests = append(tests, file)
			}
		}
		if len(tests) == 0 || len(tests) == total {
			return nil
		}
		if pattern != "" {
			// Keep unittest discovery's import root, package setup and loaders.
			if len(tests) != 1 || path.Dir(tests[0]) != dir {
				return nil
			}
			return append(slices.Clone(args[:len(args)-1]), path.Base(tests[0]))
		}
		slices.Sort(tests)
		if dir == "tests" {
			i := slices.Index(args, dir)
			return slices.Replace(slices.Clone(args), i, i+1, tests...)
		}
		return slices.Concat(args, tests)
	}}
}

func sharedPython(file string) bool {
	switch path.Base(file) {
	case "__init__.py", "conftest.py", "setup.py", "sitecustomize.py", "usercustomize.py":
		return true
	}
	return false
}
