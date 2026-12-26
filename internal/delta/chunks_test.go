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
	chunks := make([]Chunk, MinFile/MaxChunk)
	for i := range chunks {
		chunks[i].Size = MaxChunk
	}
	for _, size := range []uint32{0, MaxChunk - 1, MaxChunk + 1} {
		chunks[len(chunks)-1].Size = size
		wire.Reset()
		if err := WriteIndex(&wire, chunks); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadIndex(&wire, MinFile); err == nil {
			t.Errorf("accepted invalid final chunk size %d", size)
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
