package worker

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func builderMemory() (uint64, bool) {
	return linuxMemory(os.DirFS("/"))
}

func linuxMemory(root fs.FS) (uint64, bool) {
	data, _ := fs.ReadFile(root, "proc/meminfo")
	var total, available uint64
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, _ = strconv.ParseUint(fields[1], 10, 64)
		case "MemAvailable:":
			available, _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	total, available = total<<10, available<<10

	// /proc/meminfo describes the host even in a constrained cgroup.
	// Check the unified hierarchy, including limits on parent slices.
	group, _ := fs.ReadFile(root, "proc/self/cgroup")
	for line := range strings.Lines(string(group)) {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok {
			continue
		}
		for path = filepath.Clean("/" + path); ; path = filepath.Dir(path) {
			dir := filepath.Join("sys/fs/cgroup", path)
			if limit, ok := readBytes(root, dir, "memory.max"); ok {
				total = min(total, limit)
				if used, ok := readBytes(root, dir, "memory.current"); ok {
					available = min(available, limit-min(used, limit))
				}
			}
			if path == "/" {
				break
			}
		}
	}
	return total, available < memoryPerJob
}

func readBytes(root fs.FS, dir, name string) (uint64, bool) {
	data, _ := fs.ReadFile(root, filepath.Join(dir, name))
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	return n, err == nil
}
