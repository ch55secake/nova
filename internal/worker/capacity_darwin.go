package worker

import "golang.org/x/sys/unix"

func builderMemory() (uint64, bool) {
	total, _ := unix.SysctlUint64("hw.memsize")
	level, _ := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	// macOS reports normal, warning and critical as 1, 2 and 4.
	return total, level > 1
}
