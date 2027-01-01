package remote

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/workspace"
)

// BenchmarkQueueBurst uses the real reservation protocol with isolated builder
// homes. Build the embedded workers first; run each scenario with -benchtime=1x.
func BenchmarkQueueBurst(b *testing.B) {
	for _, tc := range []struct {
		name         string
		long, checks int
	}{
		{"idle", 0, 1},
		{"idle-burst", 0, 20},
		{"free-fallback", 1, 1},
		{"low-space", 1, 1},
		{"missing-tool", 1, 1},
		{"saturated", 2, 1},
		{"burst", 2, 20},
		{"failed-overflow", 2, 20},
		{"warm-overflow", 2, 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			primary := localSSH(b)
			primary.Stderr = io.Discard
			other := SSH{Host: "other", Stderr: io.Discard}
			vm := SSH{Host: "vm", Stderr: io.Discard}
			for _, host := range []SSH{primary, other, vm} {
				if host.Host != primary.Host {
					if err := os.MkdirAll(os.Getenv("HOME")+"-"+host.Host, 0700); err != nil {
						b.Fatal(err)
					}
				}
				if _, err := host.Deploy(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
			switch tc.name {
			case "low-space":
				other.Storage.FreeGiB = 1 << 32
			case "missing-tool":
				other.Requirements.Tools = []string{"missing-nova-test-command"}
			case "failed-overflow":
				primary.Overflow = func(context.Context, io.Writer, func(Fallback) error) error {
					return io.ErrUnexpectedEOF
				}
			case "warm-overflow":
				primary.Overflow = func(_ context.Context, _ io.Writer, take func(Fallback) error) error {
					return take(Fallback{Name: "vm", Client: vm, MaxJobs: 1})
				}
			}
			fallback := &Fallback{Name: "other", Client: other, MaxJobs: 1}
			root := b.TempDir()
			var queues []time.Duration
			var first, total time.Duration
			b.ResetTimer()
			for range b.N {
				ctx, cancel := context.WithTimeout(b.Context(), time.Minute)
				type result struct {
					queue time.Duration
					end   time.Time
					host  string
				}
				long := make(chan result, tc.long)
				short := make(chan result, tc.checks)
				run := func(id int, done chan<- result, argv ...string) {
					r := &build.Run{Started: time.Now(), Root: root, Builder: primary.Host, Argv: argv}
					source := workspace.Manifest{ID: fmt.Sprintf("%064x", id), Dir: "."}
					code, err := primary.Run(ctx, r, source, nil, 1, Streams{io.Discard, io.Discard}, fallback)
					if err != nil || code != 0 {
						b.Errorf("job %d: exit %d: %v", id, code, err)
					}
					done <- result{r.Queue, time.Now(), r.Builder}
				}
				// Start the clock only once the long jobs own their slots.
				gate := filepath.Join(b.TempDir(), "go")
				for i := range tc.long {
					ready := fmt.Sprintf("%s.%d", gate, i)
					go run(i, long, "sh", "-ec", `touch "$1"; while [ ! -f "$2" ]; do sleep 0.01; done; sleep 2`, "_", ready, gate)
					for {
						if _, err := os.Stat(ready); err == nil {
							break
						}
						select {
						case <-long:
							cancel()
							b.Fatal("long job exited before the burst")
						case <-time.After(5 * time.Millisecond):
						}
					}
				}
				start := time.Now()
				if err := os.WriteFile(gate, nil, 0600); err != nil {
					cancel()
					b.Fatal(err)
				}
				for i := range tc.checks {
					go run(tc.long+i, short, "sleep", "0.05")
				}
				earliest, last := time.Minute, time.Duration(0)
				counts := map[string]int{}
				for range tc.checks {
					r := <-short
					queues = append(queues, r.queue)
					counts[r.host]++
					earliest = min(earliest, r.end.Sub(start))
					last = max(last, r.end.Sub(start))
				}
				for range tc.long {
					last = max(last, (<-long).end.Sub(start))
				}
				cancel()
				b.Logf("checks by builder: %v", counts)
				first += earliest
				total += last
			}
			slices.Sort(queues)
			for _, p := range []int{50, 95, 100} {
				q := queues[(len(queues)*p-1)/100]
				b.ReportMetric(q.Seconds()*1000, fmt.Sprintf("p%d-ms", p))
			}
			b.ReportMetric(first.Seconds()*1000/float64(b.N), "first-ms")
			b.ReportMetric(total.Seconds()*1000/float64(b.N), "total-ms")
		})
	}
}
