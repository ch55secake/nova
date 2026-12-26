package remote

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

// Use the same loopback SSH transport for both strategies. The chunk receiver
// retains the previous chunks and reconstructs the file after each update.
func BenchmarkIncremental(b *testing.B) {
	const size, block = 32 << 20, 64 << 10
	data := make([]byte, size)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	for _, chunked := range []bool{false, true} {
		name := "rsync"
		if chunked {
			name = "chunks"
		}
		b.Run(name, func(b *testing.B) {
			client := localSSH(b)
			dir, home := b.TempDir(), os.Getenv("HOME")
			path := filepath.Join(dir, "input")
			write := func(path string, p []byte) {
				if err := os.WriteFile(path, p, 0600); err != nil {
					b.Fatal(err)
				}
			}
			read := func(path string) []byte {
				p, err := os.ReadFile(path)
				if err != nil {
					b.Fatal(err)
				}
				return p
			}
			var previous [size / block][32]byte
			var elapsed time.Duration
			var payload int64
			for n := 0; n <= b.N; n++ {
				data[size/2+13] ^= 1
				write(path, data)
				start := time.Now()
				args := []string{"-lptcR", "--stats", "-e", client.rsyncSSH()}
				var chunks []string
				if chunked {
					p := read(path)
					for i := range previous {
						chunk := p[i*block : (i+1)*block]
						sum := sha256.Sum256(chunk)
						file := fmt.Sprintf("block-%04d", i)
						chunks = append(chunks, file)
						if previous[i] != sum {
							write(filepath.Join(dir, file), chunk)
							args = append(args, "./"+file)
							previous[i] = sum
						}
					}
				} else {
					args = append(args, "./input")
				}
				cmd := exec.Command("rsync", append(args, client.Host+":./")...)
				cmd.Dir, cmd.Stderr = dir, client.Stderr
				var stats build.Transfer
				if err := transfer(cmd, &stats); err != nil {
					b.Fatalf("%v: %v", err, client.Stderr)
				}
				dst := filepath.Join(home, "input")
				if chunked {
					buf := make([]byte, 0, size)
					for _, file := range chunks {
						buf = append(buf, read(filepath.Join(home, file))...)
					}
					write(dst, buf)
				}
				if n > 0 {
					elapsed += time.Since(start)
					payload += stats.Bytes
				}
				if !bytes.Equal(read(dst), data) {
					b.Fatal("incorrect reconstruction")
				}
			}
			b.ReportMetric(float64(elapsed.Nanoseconds())/float64(b.N), "ns/op")
			b.ReportMetric(float64(payload)/float64(b.N), "literal-B/op")
		})
	}
}
