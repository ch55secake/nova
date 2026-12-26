package remote

import (
	"bufio"
	"compress/flate"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/delta"
)

func (s *session) fetchFile(ctx context.Context, local, stage *os.Root, path string, file *delta.File, stats *build.Transfer) error {
	// Only use the client's already validated path. Never write to the basis.
	if err := stage.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	dst, err := stage.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	old, _ := local.Open(path)
	if old != nil {
		defer func() { _ = old.Close() }()
	}
	err = s.reconstruct(ctx, old, dst, file.Size, stats)
	if err == nil {
		err = dst.Chmod(file.Mode.Perm())
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return stage.Chtimes(path, file.Modified, file.Modified)
}

func (s *session) reconstruct(ctx context.Context, old *os.File, dst io.Writer, size int64, stats *build.Transfer) error {
	var previous []delta.Chunk
	if old != nil {
		if st, err := old.Stat(); err == nil && st.Mode().IsRegular() && st.Size() <= delta.MaxFile {
			// An unreadable or missing basis just needs a full download.
			previous, _ = delta.Scan(ctx, old, st.Size())
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The JSON decoder can read ahead into the binary index. Consume the
	// encoder's single newline, never trim whitespace from binary data.
	wire := bufio.NewReader(io.MultiReader(s.dec.Buffered(), s.out))
	if sep, err := wire.ReadByte(); err != nil {
		return fmt.Errorf("read artifact header: %w", err)
	} else if sep != '\n' {
		return fmt.Errorf("invalid artifact header terminator")
	}
	chunks, err := delta.ReadIndex(wire, size)
	if err != nil {
		return fmt.Errorf("read artifact index: %w", err)
	}
	if !slices.Equal(previous, chunks) {
		stats.Files++
	}
	offsets := make(map[delta.Chunk]int64, len(previous))
	var offset int64
	for _, chunk := range previous {
		offsets[chunk] = offset
		offset += int64(chunk.Size)
	}
	want := make([]byte, len(chunks))
	for i, chunk := range chunks {
		if _, ok := offsets[chunk]; !ok {
			want[i] = 1
		}
	}
	var data io.ReadCloser
	if slices.Contains(want, 1) {
		if err := s.enc.Encode(want); err != nil {
			return fmt.Errorf("request artifact chunks: %w", err)
		}
		data = flate.NewReader(wire)
		defer func() { _ = data.Close() }()
	}
	// Recheck both sources: the installed file may have changed since Scan.
	buf := make([]byte, delta.MaxChunk)
	for i, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := buf[:chunk.Size]
		if want[i] != 0 {
			n, err := io.ReadFull(data, p)
			stats.Bytes += int64(n)
			if err != nil {
				return fmt.Errorf("read artifact data: %w", err)
			}
		} else if _, err := old.ReadAt(p, offsets[chunk]); err != nil {
			return fmt.Errorf("reuse artifact data: %w", err)
		}
		if delta.Identify(p) != chunk {
			return fmt.Errorf("artifact chunk %d checksum mismatch", i)
		}
		if _, err := dst.Write(p); err != nil {
			return err
		}
	}
	if data != nil {
		if _, err := io.ReadFull(data, buf[:1]); err == nil {
			return fmt.Errorf("unexpected extra artifact data")
		} else if err != io.EOF {
			return fmt.Errorf("finish artifact stream: %w", err)
		}
	}
	return nil
}
