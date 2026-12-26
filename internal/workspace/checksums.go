package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// Bound both the control message and the amount read before rsync. Zero
// digests mean "use rsync", including links, large files and read errors.
const MaxCompareFiles = 16384

// SourceChecksums runs independently on the client and reserved replica.
// Hash the bytes even for files with identical size and modification time.
func SourceChecksums(ctx context.Context, dir string, files []string) []byte {
	if len(files) == 0 || len(files) > MaxCompareFiles {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	sums := make([]byte, len(files)*sha256.Size)
	buf := make([]byte, 0, 64<<10)
	budget := int64(64 << 20)
	for i, name := range files {
		if ctx.Err() != nil {
			return nil
		}
		if !filepath.IsLocal(name) {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > min(budget, 1<<20) {
			continue
		}
		budget -= info.Size()
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		// -pt compares permission bits and whole seconds on the wire.
		buf = binary.LittleEndian.AppendUint32(buf[:0], uint32(info.Mode()))
		buf = binary.LittleEndian.AppendUint64(buf, uint64(info.ModTime().Unix()))
		n := len(buf) + int(info.Size())
		buf = slices.Grow(buf, int(info.Size())+1)
		read, err := f.Read(buf[len(buf) : n+1])
		_ = f.Close()
		if read != int(info.Size()) || err != nil && err != io.EOF {
			continue
		}
		sum := sha256.Sum256(buf[:n])
		copy(sums[i*sha256.Size:], sum[:])
	}
	return sums
}

// ChangedSources selects only local manifest entries. A worker never gets
// to supply paths, even if its response is incomplete or malformed.
func ChangedSources(files []string, local, remote []byte) []string {
	if len(local) == 0 || len(local) != len(files)*sha256.Size || len(remote) != len(local) {
		return files
	}
	var changed []string
	for i, name := range files {
		at := i * sha256.Size
		sum := [sha256.Size]byte(local[at:])
		if sum == [sha256.Size]byte{} || sum != [sha256.Size]byte(remote[at:]) {
			changed = append(changed, name)
		}
	}
	return changed
}
