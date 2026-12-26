package worker

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/config"
)

type StorageRequest struct {
	Limits     config.Storage
	Apply, All bool
}

type StorageReport struct {
	Free, Used int64
	Entries    []StorageEntry
}

type StorageEntry struct {
	ID          string
	Used        int64
	Last        time.Time
	Busy, Evict bool
}

func available(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}

// The caller already holds its replica lock. Always check free space, but
// amortize the recursive budget scan across builds on the same account.
func admitStorage(ctx context.Context, dir string, limits config.Storage) (bool, error) {
	if limits == (config.Storage{}) {
		return true, nil
	}
	if err := limits.Validate(); err != nil {
		return false, err
	}
	free, err := available(dir)
	if err != nil {
		return false, err
	}
	stamp := filepath.Join(dir, "storage.checked")
	if free >= limits.FreeGiB<<30 {
		if limits.MaxGiB == 0 {
			return true, nil
		}
		if st, err := os.Stat(stamp); err == nil && time.Since(st.ModTime()) < 5*time.Minute {
			if data, err := os.ReadFile(stamp); err == nil && string(data) == fmt.Sprint(limits.MaxGiB) {
				return true, nil
			}
		}
	}
	report, err := Storage(ctx, dir, StorageRequest{Limits: limits, Apply: true})
	if err != nil {
		return false, err
	}
	if limits.MaxGiB != 0 && report.Used <= limits.MaxGiB<<30 {
		_ = os.WriteFile(stamp, []byte(fmt.Sprint(limits.MaxGiB)), 0600)
	}
	return report.Free >= limits.FreeGiB<<30, nil
}

// Locks live in the primary directory, even for replicas. Never remove or
// replace them: queued workers may already have the lock inode open.
var replicaName = regexp.MustCompile(`^([0-9a-f]{64})(?:-([1-9][0-9]*))?$`)

func Storage(ctx context.Context, dir string, req StorageRequest) (StorageReport, error) {
	var report StorageReport
	if err := req.Limits.Validate(); err != nil {
		return report, err
	}
	// Serialize collectors, not builds. Workspace locks are nonblocking.
	for {
		lock, err := tryLock(filepath.Join(dir, "storage.lock"))
		if err != nil {
			return report, err
		}
		if lock != nil {
			defer func() { _ = lock.Close() }()
			break
		}
		select {
		case <-ctx.Done():
			return report, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	base := filepath.Join(dir, "workspaces")
	entries, err := os.ReadDir(base)
	if err != nil && !os.IsNotExist(err) {
		return report, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !replicaName.MatchString(entry.Name()) {
			continue
		}
		root := filepath.Join(base, entry.Name())
		meta, err := os.Lstat(filepath.Join(root, "files.json"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return report, err
		}
		if !meta.Mode().IsRegular() {
			continue
		}
		item := StorageEntry{ID: entry.Name(), Last: meta.ModTime()}
		item.Used, err = allocated(ctx, filepath.Join(root, "src"))
		if err != nil {
			return report, err
		}
		report.Used += item.Used
		report.Entries = append(report.Entries, item)
	}
	slices.SortFunc(report.Entries, func(a, b StorageEntry) int { return a.Last.Compare(b.Last) })
	report.Free, err = available(dir)
	if err != nil {
		return report, err
	}
	err = report.collect(ctx, base, req, req.Limits.MaxGiB<<30, req.Limits.FreeGiB<<30)
	return report, err
}

func (report *StorageReport) collect(ctx context.Context, base string, req StorageRequest, maxBytes, minFree int64) error {
	used, free := report.Used, report.Free
	// Don't flush every cache for an impossible free-space setting.
	if !req.All && minFree-free > used {
		return nil
	}
	for i := range report.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		item := &report.Entries[i]
		needed := req.All || free < minFree || (maxBytes > 0 && used > maxBytes)
		if err := item.inspect(base, needed, req.Apply); err != nil {
			return err
		}
		if !item.Evict {
			continue
		}
		used -= item.Used
		if req.Apply {
			// Snapshots and shared extents may retain blocks after eviction.
			actual, err := available(filepath.Dir(base))
			if err != nil {
				return err
			}
			free = actual
			report.Used, report.Free = used, free
		} else {
			free += item.Used
		}
	}
	return nil
}

// Collectors and seed readers must contend with the same lock as the
// reservation, including for replicas whose locks live in the primary.
func lockReplica(base, id string) (*os.File, error) {
	match := replicaName.FindStringSubmatch(id)
	if match == nil {
		return nil, nil
	}
	index := match[2]
	if index == "" {
		index = "0"
	}
	primary := filepath.Join(base, match[1])
	st, err := os.Lstat(primary)
	if err != nil || !st.IsDir() {
		return nil, nil
	}
	return tryLock(filepath.Join(primary, index+".lock"))
}

func (item *StorageEntry) inspect(base string, needed, apply bool) error {
	lock, err := lockReplica(base, item.ID)
	if err != nil {
		return err
	}
	if lock == nil {
		item.Busy = true
		return nil
	}
	defer func() { _ = lock.Close() }()
	root := filepath.Join(base, item.ID)
	meta := filepath.Join(root, "files.json")
	// A new build may have started and finished since the inventory scan.
	st, err := os.Lstat(meta)
	if err != nil {
		return err
	}
	if !st.ModTime().Equal(item.Last) {
		item.Busy = true
		return nil
	}
	item.Evict = needed
	if !needed || !apply {
		return nil
	}
	if err := os.RemoveAll(filepath.Join(root, "src")); err != nil {
		return err
	}
	for _, marker := range []string{"generation", seedMarker, graphMarker} {
		if err := os.Remove(filepath.Join(root, marker)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return os.Remove(meta)
}

// Count allocated blocks once per hard-linked file within a workspace.
// Active builds may rename or remove files while we walk.
func allocated(ctx context.Context, root string) (int64, error) {
	var total int64
	seen := map[uint64]bool{}
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Nlink > 1 && !info.IsDir() {
			if seen[stat.Ino] {
				return nil
			}
			seen[stat.Ino] = true
		}
		total += stat.Blocks * 512
		return nil
	})
	return total, err
}
