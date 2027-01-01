package cli

import (
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/pelletier/go-toml/v2"
)

type graphTask struct {
	Cache           string
	ID              string
	Argv            []string
	Dir             string
	Depends         []string
	Inputs, Outputs []string
	Intermediates   []string
	Requirements    workspace.Requirements
	Portable        bool

	deps  []int
	group int
}

type graphPlan struct {
	Serial  []string
	Tasks   []graphTask
	order   []int
	outputs []string
}

func within(path, parent string) bool {
	return path == parent || strings.HasPrefix(path, parent+"/")
}

func readGraph(in io.Reader, p *workspace.Project) (*graphPlan, error) {
	var g graphPlan
	if err := toml.NewDecoder(in).DisallowUnknownFields().Decode(&g); err != nil {
		return nil, fmt.Errorf("parse graph: %w", err)
	}
	if len(g.Tasks) == 0 {
		return nil, fmt.Errorf("expected at least one [[tasks]] entry")
	}
	if g.Serial != nil && (len(g.Serial) == 0 || g.Serial[0] == "" || strings.ContainsRune(strings.Join(g.Serial, ""), 0)) {
		return nil, fmt.Errorf("invalid serial check command")
	}
	ids := map[string]int{}
	var owned []string
	validID := regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
	for i := range g.Tasks {
		t := &g.Tasks[i]
		if t.Cache != "" && t.Cache != "cargo" {
			return nil, fmt.Errorf("task %s: unsupported compiler cache %q", t.ID, t.Cache)
		}
		if _, ok := ids[t.ID]; ok || !validID.MatchString(t.ID) {
			return nil, fmt.Errorf("invalid or duplicate task ID %q", t.ID)
		}
		ids[t.ID] = i
		if len(t.Argv) == 0 || t.Argv[0] == "" || strings.ContainsRune(strings.Join(t.Argv, ""), 0) {
			return nil, fmt.Errorf("task %s: invalid argv", t.ID)
		}
		if t.Dir == "" {
			t.Dir = "."
		}
		if len(t.Intermediates) > 0 && t.Portable {
			return nil, fmt.Errorf("task %s: intermediate outputs require same-builder consumers", t.ID)
		}
		for _, path := range slices.Concat([]string{t.Dir}, t.Inputs, t.Outputs, t.Intermediates) {
			if !fs.ValidPath(path) || strings.ContainsRune(path, 0) || strings.Contains(strings.ToLower("/"+path+"/"), "/.git/") {
				return nil, fmt.Errorf("task %s: invalid project path %q", t.ID, path)
			}
		}
		for _, path := range slices.Concat(t.Outputs, t.Intermediates) {
			if path == "." || strings.HasPrefix(path, ".nova-artifacts-") {
				return nil, fmt.Errorf("invalid output %q", path)
			}
			for _, other := range owned {
				a, b := strings.ToLower(path), strings.ToLower(other)
				if within(a, b) || within(b, a) {
					return nil, fmt.Errorf("conflicting outputs %q and %q", path, other)
				}
			}
			for _, name := range p.Source.Files {
				a, b := strings.ToLower(name), strings.ToLower(path)
				if within(a, b) || within(b, a) {
					return nil, fmt.Errorf("output %q overlaps source %q; exclude generated files from sync", path, name)
				}
			}
			owned = append(owned, path)
		}
		g.outputs = append(g.outputs, t.Outputs...)
	}
	if err := g.resolve(p, ids); err != nil {
		return nil, err
	}
	if len(g.Serial) > 0 && len(g.outputs) > 0 {
		return nil, fmt.Errorf("adaptive checks cannot publish task outputs; use intermediates")
	}
	return &g, nil
}

func (g *graphPlan) resolve(p *workspace.Project, ids map[string]int) error {
	// Non-portable edges form undirected placement groups. Resolve the
	// entire group before dispatch, including requirements of later joins.
	neighbors := make([][]int, len(g.Tasks))
	consumed := make([]bool, len(g.Tasks))
	for i := range g.Tasks {
		t := &g.Tasks[i]
		for _, id := range t.Depends {
			j, ok := ids[id]
			if !ok {
				return fmt.Errorf("task %s: missing dependency %q", t.ID, id)
			}
			if slices.Contains(t.deps, j) {
				return fmt.Errorf("task %s: duplicate dependency %q", t.ID, id)
			}
			t.deps = append(t.deps, j)
			consumed[j] = true
			if !g.Tasks[j].Portable {
				neighbors[i] = append(neighbors[i], j)
				neighbors[j] = append(neighbors[j], i)
			}
		}
		for _, path := range t.Inputs {
			found := path == "." || slices.ContainsFunc(p.Source.Files, func(name string) bool { return within(name, path) })
			for _, j := range t.deps {
				found = found || slices.Contains(g.Tasks[j].Outputs, path) || slices.Contains(g.Tasks[j].Intermediates, path)
			}
			if !found {
				return fmt.Errorf("task %s: input %q absent from snapshot and direct dependencies", t.ID, path)
			}
		}
		t.group = -1
	}
	for i, t := range g.Tasks {
		if !consumed[i] && len(t.Intermediates) > 0 {
			return fmt.Errorf("task %s: intermediate outputs need a consumer", t.ID)
		}
	}
	if err := g.topologicalOrder(); err != nil {
		return err
	}
	return g.placement(p.Requirements, neighbors)
}

func (g *graphPlan) topologicalOrder() error {
	seen := make([]bool, len(g.Tasks))
	active := make([]bool, len(g.Tasks))
	var visit func(int) error
	visit = func(i int) error {
		if active[i] {
			return fmt.Errorf("dependency cycle at task %s", g.Tasks[i].ID)
		}
		if seen[i] {
			return nil
		}
		active[i] = true
		for _, j := range g.Tasks[i].deps {
			if err := visit(j); err != nil {
				return err
			}
		}
		seen[i], active[i] = true, false
		g.order = append(g.order, i)
		return nil
	}
	for i := range g.Tasks {
		if err := visit(i); err != nil {
			return err
		}
	}
	return nil
}

func (g *graphPlan) placement(base workspace.Requirements, neighbors [][]int) error {
	for i := range g.Tasks {
		if g.Tasks[i].group >= 0 {
			continue
		}
		req := base
		group := []int{i}
		g.Tasks[i].group = i
		for k := 0; k < len(group); k++ {
			t := g.Tasks[group[k]]
			tools := t.Requirements.Tools
			if !strings.Contains(t.Argv[0], "/") {
				tools = append(slices.Clone(tools), t.Argv[0])
			}
			var err error
			req, err = req.With(t.Requirements.Platform, tools)
			if err != nil {
				return fmt.Errorf("task %s: %w", t.ID, err)
			}
			for _, j := range neighbors[group[k]] {
				if g.Tasks[j].group < 0 {
					g.Tasks[j].group = i
					group = append(group, j)
				}
			}
		}
		slices.Sort(req.Tools)
		req.Tools = slices.Compact(req.Tools)
		if err := remote.ValidateRequirements(req); err != nil {
			return fmt.Errorf("task %s: %w", g.Tasks[i].ID, err)
		}
		for _, j := range group {
			g.Tasks[j].Requirements = req
		}
	}
	return nil
}

func (g *graphPlan) explain(d display) error {
	if len(g.Serial) > 0 {
		d.field("Serial", commandLine(g.Serial))
	}
	for pos, i := range g.order {
		t := g.Tasks[i]
		if pos > 0 || len(g.Serial) > 0 {
			if err := d.line(""); err != nil {
				return err
			}
		}
		if err := d.line(d.heading(t.ID) + ": " + commandLine(t.Argv)); err != nil {
			return err
		}
		if t.Dir != "." {
			d.field("  Directory", displayArg(t.Dir))
		}
		if len(t.Depends) > 0 {
			d.field("  After", strings.Join(t.Depends, ", "))
		}
		d.field("  Builder group", g.Tasks[t.group].ID+" (portable: "+yesNo(t.Portable)+")")
		if t.Requirements.Platform != "" {
			d.field("  Platform", t.Requirements.Platform)
		}
		for _, list := range []struct {
			label string
			items []string
		}{
			{"Tools", t.Requirements.Tools},
			{"Inputs", t.Inputs},
			{"Outputs", t.Outputs},
			{"Builder outputs", t.Intermediates},
		} {
			if len(list.items) > 0 {
				d.field("  "+list.label, commandLine(list.items))
			}
		}
		if t.Cache != "" {
			d.field("  Cache", t.Cache)
		}
	}
	return nil
}
