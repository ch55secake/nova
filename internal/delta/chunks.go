// Package delta describes one large artifact as an ordered list of verified
// chunks. Neither endpoint needs a persistent block store.
package delta

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"time"
)

// Bound the inventory independently of the contents. Larger files use rsync.
const (
	MinFile  = 8 << 20
	MaxFile  = 1 << 30
	minChunk = 8 << 10
	MaxChunk = 64 << 10
)

type File struct {
	Size     int64       `json:"size"`
	Mode     os.FileMode `json:"mode"`
	Modified time.Time   `json:"modified"`
}

type Chunk struct {
	Size uint32
	Hash [sha256.Size]byte
}

func Identify(p []byte) Chunk {
	return Chunk{uint32(len(p)), sha256.Sum256(p)}
}

var gear = func() [256]uint64 {
	var table [256]uint64
	rng := rand.NewPCG(1, 2)
	for i := range table {
		table[i] = rng.Uint64()
	}
	return table
}()

// Gear's rolling hash forgets earlier bytes as it shifts, so an insertion
// needn't invalidate the rest of the file. Only SHA-256 identifies content.
func boundary(p []byte) int {
	var h uint64
	for i := minChunk; i < len(p); i++ {
		h = h<<1 + gear[p[i]]
		if h>>50 == 0 {
			return i + 1
		}
	}
	return len(p)
}

func Scan(ctx context.Context, src io.Reader, size int64) ([]Chunk, error) {
	r := bufio.NewReaderSize(src, MaxChunk)
	var chunks []Chunk
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, err := r.Peek(int(min(size, MaxChunk)))
		if err != nil {
			return nil, err
		}
		n := boundary(p)
		chunks = append(chunks, Identify(p[:n]))
		_, _ = r.Discard(n)
		size -= int64(n)
	}
	return chunks, nil
}

// The final JSON event is followed by a count and fixed-width records. Read
// the count separately so even a corrupt index cannot dictate allocation.
func WriteIndex(w io.Writer, chunks []Chunk) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(chunks))); err != nil {
		return err
	}
	return binary.Write(w, binary.BigEndian, chunks)
}

func ReadIndex(r io.Reader, size int64) ([]Chunk, error) {
	var count uint32
	if err := binary.Read(r, binary.BigEndian, &count); err != nil {
		return nil, err
	}
	if size < MinFile || size > MaxFile || int64(count) > (size+minChunk-1)/minChunk || int64(count)*MaxChunk < size {
		return nil, fmt.Errorf("invalid artifact index: %d chunks for %d bytes", count, size)
	}
	chunks := make([]Chunk, count)
	if err := binary.Read(r, binary.BigEndian, chunks); err != nil {
		return nil, err
	}
	var total int64
	for i, c := range chunks {
		if c.Size == 0 || c.Size > MaxChunk || (c.Size < minChunk && i != len(chunks)-1) {
			return nil, fmt.Errorf("invalid artifact chunk size %d", c.Size)
		}
		total += int64(c.Size)
	}
	if total != size {
		return nil, fmt.Errorf("artifact index covers %d bytes, expected %d", total, size)
	}
	return chunks, nil
}
