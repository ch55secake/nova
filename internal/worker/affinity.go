package worker

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Metadata only: never launch a toolchain probe on the reservation path.
func toolIdentity(req Request) string {
	if !req.TrackWorkspace || req.Source.Disposable || req.Bench != nil {
		return ""
	}
	h := sha256.New()
	_, _ = fmt.Fprintln(h, req.Source.Sccache)
	for _, tool := range append([]string{req.Argv[0]}, req.Tools...) {
		path, err := exec.LookPath(tool)
		if err != nil || !filepath.IsAbs(path) {
			return ""
		}
		info, err := os.Stat(path)
		if err != nil {
			return ""
		}
		_, _ = fmt.Fprintf(h, "%q:%d:%d:%d\n", path, info.Sys().(*syscall.Stat_t).Ino, info.Size(), info.ModTime().UnixNano())
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// The marker lives beside the inventory, outside the synced source tree.
// Busy offers are read-only. Only a selected worker holding the replica
// lock can create a marker, before prepare replaces files.json.
func generation(dir string, create bool) string {
	path := filepath.Join(dir, "generation")
	if st, err := os.Stat(filepath.Join(dir, "src")); err == nil && st.IsDir() {
		if _, err := os.Stat(filepath.Join(dir, "files.json")); err == nil {
			if data, err := os.ReadFile(path); err == nil && len(data) == 32 {
				return string(data)
			}
		}
	}
	if create {
		var id [16]byte
		_, _ = rand.Read(id[:])
		value := fmt.Sprintf("%x", id)
		if os.MkdirAll(dir, 0700) == nil && os.WriteFile(path, []byte(value), 0600) == nil {
			return value
		}
	}
	return ""
}
