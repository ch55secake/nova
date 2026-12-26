package remote

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

// Use the same warmed replica, real worker and loopback SSH for each
// comparison. Include scanning, sync and execution but not deployment.
func BenchmarkSourceSync(b *testing.B) {
	client := localSSH(b)
	d, err := client.Deploy(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	write := func(i int, n int) {
		path := filepath.Join(dir, fmt.Sprintf("pkg%03d/file%04d", i/20, i))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fmt.Sprintf("%08d%s", n, strings.Repeat("x", 4088))), 0600); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 1000 {
		write(i, 0)
	}
	current := 0
	run := func(compare bool) int64 {
		p, err := workspace.Scan(b.Context(), dir)
		if err != nil {
			b.Fatal(err)
		}
		req := worker.Request{Protocol: worker.Protocol, Source: p.Source, Argv: []string{"true"}, MaxJobs: 1, TrackWorkspace: true}
		s, err := client.start(b.Context(), d, req)
		if err != nil {
			b.Fatal(err)
		}
		if !compare {
			s.hint.Generation = ""
		}
		r := &build.Run{Root: dir, Started: time.Now()}
		if code, err := s.run(b.Context(), r, Streams{io.Discard, io.Discard}); err != nil || code != 0 {
			b.Fatalf("status %d: %v, %v", code, err, client.Stderr)
		}
		return r.Upload.Files
	}
	if n := run(false); n != 1000 {
		b.Fatalf("cold upload: %d", n)
	}
	for _, edits := range []int{0, 1} {
		for _, compare := range []bool{false, true} {
			b.Run(fmt.Sprintf("edits=%d/compare=%t", edits, compare), func(b *testing.B) {
				for b.Loop() {
					if edits > 0 {
						current++
						write(0, current)
					}
					if files := run(compare); files != int64(edits) {
						b.Fatalf("uploaded %d, want %d", files, edits)
					}
				}
			})
		}
	}
}
