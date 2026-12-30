package delta

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

func TestRejectInvalidIndex(t *testing.T) {
	var wire bytes.Buffer
	if err := binary.Write(&wire, binary.BigEndian, ^uint32(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(&wire, MinFile); err == nil {
		t.Fatal("accepted unbounded chunk count")
	}
	chunks := make([]Chunk, MinFile/MaxChunk+1)
	for i := range chunks {
		chunks[i].Size = MaxChunk
	}
	for _, tc := range []struct {
		prev, last uint32
		size       int64
		valid      bool
	}{
		{MaxChunk - 1, 1, MinFile, true},
		{1, MaxChunk - 1, MinFile, false}, // only the tail can be short
		{MaxChunk, 0, MinFile, false},
		{MaxChunk - 1, MaxChunk + 1, MinFile + MaxChunk, false},
		{MaxChunk, MaxChunk - 1, MinFile + MaxChunk, false}, // wrong total
	} {
		chunks[len(chunks)-2].Size = tc.prev
		chunks[len(chunks)-1].Size = tc.last
		wire.Reset()
		if err := WriteIndex(&wire, chunks); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadIndex(&wire, tc.size); (err == nil) != tc.valid {
			t.Errorf("last sizes %d, %d for %d bytes: %v", tc.prev, tc.last, tc.size, err)
		}
	}
}

func TestReuseAfterInsertion(t *testing.T) {
	original := make([]byte, MinFile)
	rng := rand.NewChaCha8([32]byte{1, 2, 3})
	_, _ = rng.Read(original)
	before, err := Scan(t.Context(), bytes.NewReader(original), int64(len(original)))
	if err != nil {
		t.Fatal(err)
	}
	edited := append([]byte("inserted prefix"), original...)
	after, err := Scan(t.Context(), bytes.NewReader(edited), int64(len(edited)))
	if err != nil {
		t.Fatal(err)
	}
	have := make(map[Chunk]bool)
	for _, chunk := range before {
		have[chunk] = true
	}
	var reused int
	for _, chunk := range after {
		if have[chunk] {
			reused += int(chunk.Size)
		}
	}
	if reused < len(original)*9/10 {
		t.Fatalf("only reused %d of %d bytes after insertion", reused, len(original))
	}
}
