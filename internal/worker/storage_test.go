package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/config"
)

func TestStorageCollection(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "workspaces")
	id := strings.Repeat("a", 64)
	newest := strings.Repeat("b", 64)
	sentinel := filepath.Join(dir, "keep")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{id + "-1", id, newest, "unmanaged"} {
		root := filepath.Join(base, name)
		src := filepath.Join(root, "src")
		if err := os.MkdirAll(src, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sentinel, filepath.Join(src, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "cache"), make([]byte, 16384), 0600); err != nil {
			t.Fatal(err)
		}
		meta := filepath.Join(root, "files.json")
		if err := os.WriteFile(meta, []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(int64(i+1), 0)
		if err := os.Chtimes(meta, when, when); err != nil {
			t.Fatal(err)
		}
	}
	primary := filepath.Join(base, id)
	if marker := generation(primary, true); marker == "" || marker != generation(primary, false) {
		t.Fatal("missing workspace identity")
	}
	if err := os.WriteFile(filepath.Join(primary, seedMarker), []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	lock, err := tryLock(filepath.Join(base, id, "1.lock"))
	if err != nil || lock == nil {
		t.Fatal("hold replica", err)
	}
	defer func() { _ = lock.Close() }()
	r, err := Storage(t.Context(), dir, StorageRequest{All: true})
	if err != nil || len(r.Entries) != 3 || !r.Entries[0].Busy || r.Entries[0].Evict || !r.Entries[1].Evict || r.Used == 0 {
		t.Fatalf("preview: %+v %v", r, err)
	}
	if err := r.collect(t.Context(), base, StorageRequest{Apply: true}, r.Used-1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, id, "src")); !os.IsNotExist(err) {
		t.Fatal("oldest idle tree retained")
	}
	if generation(primary, false) != "" {
		t.Fatal("evicted workspace still warm")
	}
	if _, err := os.Lstat(filepath.Join(primary, seedMarker)); !os.IsNotExist(err) {
		t.Fatal("evicted workspace still advertised as a seed")
	}
	for _, path := range []string{sentinel, filepath.Join(base, id, "1.lock"), filepath.Join(base, id+"-1", "src"), filepath.Join(base, newest, "src"), filepath.Join(base, "unmanaged", "src")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := admitStorage(t.Context(), dir, config.Storage{MaxGiB: 1}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := admitStorage(t.Context(), dir, config.Storage{MaxGiB: 1, FreeGiB: 1 << 32}); err != nil || ok {
		t.Fatal("cached budget bypassed free-space check", ok, err)
	}
	if _, err := os.Stat(filepath.Join(base, newest, "src")); err != nil {
		t.Fatal("impossible threshold flushed caches", err)
	}
}
