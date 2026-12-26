package worker

import (
	"compress/flate"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/ch55secake/nova/internal/delta"
	"github.com/ch55secake/nova/internal/workspace"
)

// A successful exit can offer a single file on the still-reserved session.
// Without an offer the client retrieves the outputs over rsync as usual.
func sendFile(ctx context.Context, root, path string, result Event, out io.Writer, fetch <-chan []byte) error {
	enc := json.NewEncoder(out)
	tree, err := os.OpenRoot(root)
	if err != nil {
		return enc.Encode(result)
	}
	defer func() { _ = tree.Close() }()
	if err := workspace.CheckArtifact(tree, path, true); err != nil {
		result.Type, result.Data = "artifact_error", []byte(err.Error())
		return enc.Encode(result)
	}
	f, err := tree.Open(path)
	if err != nil {
		return enc.Encode(result)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < delta.MinFile || info.Size() > delta.MaxFile {
		return enc.Encode(result)
	}
	result.File = &delta.File{Size: info.Size(), Mode: info.Mode().Perm(), Modified: info.ModTime()}
	if err := enc.Encode(result); err != nil {
		return err
	}
	// Both ends scan concurrently. A client with all chunks can finish
	// without a request, closing stdin to release the reservation.
	chunks, err := delta.Scan(ctx, f, info.Size())
	if err != nil {
		return fmt.Errorf("index artifact %q: %w", path, err)
	}
	if err := delta.WriteIndex(out, chunks); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case want := <-fetch:
		return sendChunks(ctx, f, out, chunks, want)
	}
}

// Concatenate the requested chunks in file order in a single DEFLATE stream.
func sendChunks(ctx context.Context, f *os.File, out io.Writer, chunks []delta.Chunk, want []byte) error {
	if len(want) != len(chunks) {
		return fmt.Errorf("invalid artifact request")
	}
	w, _ := flate.NewWriter(out, flate.BestSpeed)
	var offset int64
	buf := make([]byte, delta.MaxChunk)
	for i, chunk := range chunks {
		if ctx.Err() != nil {
			return nil
		}
		if want[i] != 0 {
			p := buf[:chunk.Size]
			if _, err := f.ReadAt(p, offset); err != nil {
				return err
			}
			if _, err := w.Write(p); err != nil {
				return err
			}
		}
		offset += int64(chunk.Size)
	}
	return w.Close()
}
