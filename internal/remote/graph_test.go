package remote

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func graphRun(t testing.TB, client SSH, d Deployment, source workspace.Manifest, script string) build.Run {
	t.Helper()
	var diag bytes.Buffer
	client.Stderr = &diag
	var id [32]byte
	_, _ = rand.Read(id[:])
	source.ID, source.Disposable = fmt.Sprintf("%x", id), true
	req := worker.Request{Protocol: worker.Protocol, Source: source, Argv: []string{"sh", "-ec", script}, MaxJobs: 2}
	r := build.Run{Started: time.Now(), Root: source.Snapshot}
	if code, err := client.schedule(t.Context(), d, req, &r, Streams{&diag, &diag}, nil); err != nil || code != 0 {
		t.Fatalf("graph status %d: %v %s", code, err, diag.String())
	}
	return r
}

func testGraphSnapshots(t *testing.T, client SSH, d Deployment) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("input", "original")
	if err := os.Symlink("input", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	g := &workspace.GraphSnapshot{Base: strings.Repeat("9", 64), Token: rand.Text(), Count: 2}
	src := workspace.Manifest{Snapshot: dir, Graph: g, Dir: ".", Files: []string{"input", "link"}}
	graphRun(t, client, d, src, `test -x input; echo bad > input; touch private`)
	if r := graphRun(t, client, d, src, `test "$(cat link)" = original; test ! -e private`); r.Upload.Files != 0 {
		t.Fatalf("uploaded source twice: %+v", r.Upload)
	}
	write("result", "dependency")
	src.Files = append(src.Files, "result")
	graphRun(t, client, d, src, `test "$(cat result)" = dependency; test "$(cat input)" = original`)
	write("input", "modified")
	g.Token = rand.Text()
	graphRun(t, client, d, src, `test "$(cat link)" = modified`)
	src.Files = src.Files[:g.Count]
	g.Give = []string{"out/file", "dir"}
	graphRun(t, client, d, src, `mkdir out dir; echo compiled > out/file; echo data > dir/part`)
	g.Take, g.Give = g.Give, nil
	for range 2 {
		r := graphRun(t, client, d, src, `test "$(cat out/file)" = compiled; test "$(cat dir/part)" = data; echo bad > out/file`)
		if r.Upload.Bytes != 0 || r.Download.Bytes != 0 {
			t.Fatal("unexpected intermediate transfer")
		}
	}
	if err := client.ClearGraph(t.Context(), *g); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), g.Stage())); !os.IsNotExist(err) {
		t.Fatal("staging directory leaked")
	}
}

func BenchmarkGraphSnapshots(b *testing.B) {
	client := localSSH(b)
	d, err := client.Deploy(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	src := workspace.Manifest{Snapshot: dir, Dir: "."}
	for i := range 200 {
		name := fmt.Sprint(i)
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 4096), 0600); err != nil {
			b.Fatal(err)
		}
		src.Files = append(src.Files, name)
	}
	for _, reuse := range []bool{false, true} {
		b.Run(fmt.Sprintf("reuse=%t", reuse), func(b *testing.B) {
			var uploaded int64
			for b.Loop() {
				if reuse {
					src.Graph = &workspace.GraphSnapshot{Base: strings.Repeat("7", 64), Token: rand.Text(), Count: len(src.Files)}
				}
				for range 5 {
					uploaded += graphRun(b, client, d, src, `test -f 199; rm 199`).Upload.Bytes
				}
			}
			b.ReportMetric(float64(uploaded)/float64(b.N), "uploaded-B/batch")
		})
	}
}
