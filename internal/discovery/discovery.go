// Package discovery translates runner inventories into indivisible test groups.
// The runner owns individual cases, fixtures, output and exit status.
package discovery

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// ID identifies both the scheduled group and its result, independent of order.
type Group struct {
	ID   string
	Argv []string
}

const MaxGroups = 1024

type Adapter struct {
	Probe   []string
	Groups  func([]byte) []Group
	OneLane bool
}

// Match accepts only invocations whose selection can be reproduced. A nil
// adapter or an ambiguous inventory means run the original argv once.
func Match(args []string) *Adapter {
	if len(args) < 3 || args[1] != "test" {
		return nil
	}
	switch args[0] {
	case "go":
		return goPackages(args)
	case "cargo":
		return cargoTargets(args)
	}
	return nil
}

func goPackages(args []string) *Adapter {
	pattern := -1
	probe := []string{"go", "list"}
	for i := 2; i < len(args); i++ {
		key, _, inline := strings.Cut(args[i], "=")
		switch key {
		case "-race":
			probe = append(probe, args[i])
		case "-v", "-short":
		case "-count", "-timeout", "-run", "-skip":
			if !inline {
				i++
			}
			if i >= len(args) {
				return nil
			}
		default:
			if pattern != -1 || !strings.HasPrefix(args[i], "./") || !strings.HasSuffix(args[i], "/...") {
				return nil
			}
			pattern = i
		}
	}
	if pattern < 0 {
		return nil
	}
	return &Adapter{Probe: append(probe, args[pattern]), Groups: func(data []byte) []Group {
		var groups []Group
		seen := map[string]bool{}
		for pkg := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
			if len(groups) >= MaxGroups || !safeName.MatchString(pkg) || seen[pkg] || strings.Contains(pkg, "...") || slices.Contains([]string{"std", "cmd", "all"}, pkg) {
				return nil
			}
			seen[pkg] = true
			argv := slices.Clone(args)
			argv[pattern] = pkg
			groups = append(groups, Group{"go:" + pkg, argv})
		}
		return groups
	}}
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./~-]*$`)

func cargoTargets(args []string) *Adapter {
	// --tests includes unit harnesses. Require --no-fail-fast so that a
	// failed executable cannot suppress subsequent executables.
	if len(args) < 7 || !slices.Equal(args[2:4], []string{"--locked", "-p"}) || !safeName.MatchString(args[4]) ||
		!slices.Equal(args[5:7], []string{"--tests", "--no-fail-fast"}) {
		return nil
	}
	if len(args) > 7 && args[7] != "--" {
		return nil
	}
	for _, arg := range args[min(8, len(args)):] {
		if strings.HasPrefix(arg, "-") && !slices.Contains([]string{"--ignored", "--include-ignored", "--exact", "--nocapture", "--skip"}, arg) {
			return nil
		}
	}
	return &Adapter{
		Probe:   []string{"cargo", "metadata", "--locked", "--no-deps", "--format-version", "1"},
		OneLane: true,
		Groups:  func(data []byte) []Group { return cargoGroups(args, data) },
	}
}

func cargoGroups(args []string, data []byte) []Group {
	var meta struct {
		Packages []struct {
			Name    string
			Targets []struct {
				Name     string
				Kind     []string
				Test     *bool
				Required []string `json:"required-features"`
			}
		}
	}
	if json.Unmarshal(data, &meta) != nil {
		return nil
	}
	var groups []Group
	seen := map[string]bool{}
	for _, pkg := range meta.Packages {
		if pkg.Name != args[4] {
			continue
		}
		for _, t := range pkg.Targets {
			if len(t.Kind) != 1 || t.Test == nil || len(t.Required) > 0 {
				return nil
			}
			if !*t.Test {
				continue
			}
			kind := t.Kind[0]
			id := "cargo:" + pkg.Name + ":" + kind + ":" + t.Name
			if len(groups) >= MaxGroups || seen[id] || !safeName.MatchString(t.Name) {
				return nil
			}
			seen[id] = true
			argv := slices.Clone(args)
			switch kind {
			case "lib":
				argv[5] = "--lib"
			case "bin", "test":
				argv = slices.Replace(argv, 5, 6, "--"+kind, t.Name)
			default:
				return nil
			}
			groups = append(groups, Group{id, argv})
		}
	}
	return groups
}
