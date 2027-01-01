package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
)

const diamond = `
[[tasks]]
id="join"
argv=["sh","-c","cat out/a out/b"]
depends=["a","b"]
inputs=["out/a","out/b"]
[[tasks]]
id="seed"
argv=["sh","-c","generate"]
outputs=["out/seed"]
portable=true
[[tasks]]
id="a"
argv=["sh","-c","left"]
depends=["seed"]
outputs=["out/a"]
portable=true
[[tasks]]
id="b"
argv=["sh","-c","right"]
depends=["seed"]
outputs=["out/b"]
portable=true
`

func TestGraphValidation(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{
		{`id="seed"`, `id="a"`, "duplicate"},
		{`outputs=["out/seed"]`, `intermediates=["out/seed"]`, "same-builder"},
		{`inputs=["out/a","out/b"]`, `intermediates=["out/a"]`, "conflicting"},
		{`id="seed"`, `id="gone"`, "missing dependency"},
		{`id="seed"`, `id="seed"` + "\ndepends=[\"join\"]", "cycle"},
		{`outputs=["out/a"]`, `outputs=["out"]`, "conflicting outputs"},
		{`outputs=["out/a"]`, `outputs=["../a"]`, "invalid project path"},
		{`inputs=["out/a","out/b"]`, `inputs=["out/seed"]`, "absent"},
		{`portable=true`, `requirements.platform="linux/amd64"`, "conflicts"},
	} {
		p := &workspace.Project{Requirements: workspace.Requirements{Platform: "darwin/arm64"}}
		_, err := readGraph(strings.NewReader(strings.Replace(diamond, tc.from, tc.to, 1)), p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.want, err)
		}
	}
}

func TestLocalGraphEdge(t *testing.T) {
	plan := strings.Replace(diamond, "outputs=[\"out/seed\"]\nportable=true", "intermediates=[\"out/seed\"]", 1)
	p := &workspace.Project{Source: workspace.Manifest{Graph: &workspace.GraphSnapshot{Token: "test"}}}
	g, err := readGraph(strings.NewReader(plan), p)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(g.outputs, "out/seed") || g.Tasks[1].group != g.Tasks[2].group || g.Tasks[2].group != g.Tasks[3].group {
		t.Fatal("local outputs published or not pinned")
	}
	for _, i := range []int{2, 3} {
		m := g.project(p, g.Tasks[i]).Source
		if len(m.Files) != 0 || !slices.Equal(m.Graph.Take, []string{"out/seed"}) {
			t.Fatalf("forwarded via client: %+v", m)
		}
	}
}

func TestGraphDiamond(t *testing.T) {
	g, err := readGraph(strings.NewReader(diamond), &workspace.Project{})
	if err != nil {
		t.Fatal(err)
	}
	hosts := map[int][]shardHost{}
	for i := range g.Tasks {
		hosts[i] = []shardHost{{name: "first", slots: 1}, {name: "second", slots: 1}}
	}
	var mu sync.Mutex
	finished := map[int]bool{}
	results := baseline(g, hosts).run(t.Context(), func(i int, h shardHost) shardResult {
		mu.Lock()
		defer mu.Unlock()
		if finished[i] {
			t.Errorf("repeated %d", i)
		}
		for _, j := range g.Tasks[i].deps {
			if !finished[j] {
				t.Errorf("premature %d", i)
			}
		}
		finished[i] = true
		return shardResult{run: build.Run{Status: "succeeded", Builder: h.name}}
	})
	if len(finished) != 4 || results[2].run.Builder == results[3].run.Builder {
		t.Fatalf("dispatch: %+v", results)
	}
}

func TestGraphChainAffinity(t *testing.T) {
	g, err := readGraph(strings.NewReader(`
[[tasks]]
id="prepare"
argv=["./generate"]
outputs=["out"]
[[tasks]]
id="compile"
argv=["cc","two words",""]
depends=["prepare"]
inputs=["out"]
[[tasks]]
id="link"
argv=["ld"]
depends=["compile"]
requirements.platform="linux/amd64"
`), &workspace.Project{})
	if err != nil {
		t.Fatal(err)
	}
	hosts := map[int][]shardHost{0: {{name: "one", slots: 2}, {name: "two", slots: 2}}}
	var order []string
	results := baseline(g, hosts).run(t.Context(), func(i int, h shardHost) shardResult {
		task := g.Tasks[i]
		if task.Requirements.Platform != "linux/amd64" || !slices.Equal(task.Requirements.Tools, []string{"cc", "ld"}) {
			t.Errorf("group requirements: %+v", task)
		}
		order = append(order, task.ID)
		return shardResult{run: build.Run{Status: "succeeded", Builder: h.name}}
	})
	if !slices.Equal(order, []string{"prepare", "compile", "link"}) || !slices.Equal(g.Tasks[1].Argv, []string{"cc", "two words", ""}) {
		t.Fatalf("chain: %v %+v", order, results)
	}
	for _, result := range results {
		if result.run.Builder != results[0].run.Builder {
			t.Fatalf("split dependent tasks across builders: %+v", results)
		}
	}
}

func TestGraphFailureAndCancellation(t *testing.T) {
	g, err := readGraph(strings.NewReader(strings.ReplaceAll(diamond, "portable=true", "")+`
[[tasks]]
id="independent"
argv=["true"]
`), &workspace.Project{})
	if err != nil {
		t.Fatal(err)
	}
	hosts := map[int][]shardHost{0: {{name: "first", slots: 1}}, 4: {{name: "first", slots: 1}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, stop := range []bool{false, true} {
		var calls []int
		results := baseline(g, hosts).run(ctx, func(i int, h shardHost) shardResult {
			calls = append(calls, i)
			if i == 1 {
				if stop {
					cancel()
				}
				return shardResult{run: build.Run{Status: "failed"}, err: ExitCode(19)}
			}
			return shardResult{run: build.Run{Status: "succeeded"}}
		})
		if stop {
			if !slices.Equal(calls, []int{1}) || results[4].run.Status != "cancelled" {
				t.Fatalf("after cancellation %v", calls)
			}
		} else if !slices.Equal(calls, []int{1, 4}) || results[0].run.Status != "blocked" || results[1].err != ExitCode(19) {
			t.Fatalf("failure: %v %+v", calls, results)
		}
	}
}

func TestGraphLinkedSnapshot(t *testing.T) {
	root, _ := testHome(t)
	t.Chdir(root)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "base"}, {"worktree", "add", "-q", "--detach", "linked"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	t.Chdir("linked")
	write := func(name, value string) {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("input", "staged")
	if err := exec.Command("git", "add", "input").Run(); err != nil {
		t.Fatal(err)
	}
	write("input", "unstaged")
	write("untracked", "new")
	write("nova.graph.toml", diamond)
	out, err := run(filepath.Join(root, "config.toml"), "graph", "--explain")
	if err != nil || !strings.HasPrefix(out, "seed:") || !strings.Contains(out, "After: a, b") ||
		!strings.Contains(out, "Inputs: out/a out/b") || strings.Contains(out, "[]") {
		t.Fatalf("offline: %q %v", out, err)
	}
	p, err := workspace.Scan(t.Context(), filepath.Join(root, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	stage, err := os.MkdirTemp(p.Root, ".nova-artifacts-")
	if err != nil {
		t.Fatal(err)
	}
	if err := freezeGraph(t.Context(), p, stage); err != nil {
		t.Fatal(err)
	}
	write("input", "later edit")
	g, err := readGraph(strings.NewReader(diamond), p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(stage, "out"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(stage, "out/seed"), "generated")
	for _, i := range []int{2, 3} {
		task := g.project(p, g.Tasks[i])
		m := task.Source
		data, err := os.ReadFile(filepath.Join(m.Snapshot, "input"))
		if err != nil || string(data) != "unstaged" || m.Index == nil || len(m.Blobs) == 0 || !task.Dirty || !slices.Contains(m.Files, "untracked") || !slices.Contains(m.Files, "out/seed") || slices.Contains(p.Source.Files, "out/seed") {
			t.Fatalf("snapshot: %+v %v", m, err)
		}
	}
	if err := remote.PublishGraph(t.Context(), p.Root, stage, []string{"out/seed"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile("out/seed"); err != nil || string(data) != "generated" {
		t.Fatalf("%s: %v", data, err)
	}
}
