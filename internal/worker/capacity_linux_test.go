package worker

import (
	"testing"
	"testing/fstest"
)

func TestLinuxMemory(t *testing.T) {
	root := fstest.MapFS{
		"proc/meminfo":                          {Data: []byte("MemTotal: 67108864 kB\nMemAvailable: 33554432 kB\n")},
		"proc/self/cgroup":                      {Data: []byte("0::/user/session\n")},
		"sys/fs/cgroup/user/session/memory.max": {Data: []byte("max\n")},
		"sys/fs/cgroup/user/memory.max":         {Data: []byte("17179869184\n")},
		"sys/fs/cgroup/user/memory.current":     {Data: []byte("12884901888\n")},
	}
	if total, pressure := linuxMemory(root); total != 16<<30 || !pressure {
		t.Fatalf("missed pressure in parent cgroup: %d bytes, pressure %v", total, pressure)
	}
	root["sys/fs/cgroup/user/memory.current"].Data = []byte("0\n")
	if total, pressure := linuxMemory(root); total != 16<<30 || pressure {
		t.Fatalf("missed recovery: %d bytes, pressure %v", total, pressure)
	}
	delete(root, "proc/self/cgroup")
	if total, pressure := linuxMemory(root); total != 64<<30 || pressure {
		t.Fatalf("unconstrained host: %d bytes, pressure %v", total, pressure)
	}
}
