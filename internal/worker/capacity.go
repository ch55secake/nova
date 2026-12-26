package worker

import "runtime"

// A clean desktop build averaged about four busy cores and peaked at
// 5.5 GiB RSS. Budget whole builds, not individual compiler processes.
const (
	cpusPerJob   = 4
	memoryPerJob = 6 << 30
)

type Capacity struct {
	CPUs     int    `json:"cpus"`
	Memory   uint64 `json:"memory_bytes"`
	Pressure bool   `json:"memory_pressure"`
}

func Measure() Capacity {
	// Go accounts for CPU affinity and Linux container CPU quotas.
	cpus := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	memory, pressure := builderMemory()
	return Capacity{CPUs: cpus, Memory: memory, Pressure: pressure}
}

func (c Capacity) Jobs() int {
	if c.Pressure {
		return 1
	}
	return max(1, min(c.CPUs/cpusPerJob, int(c.Memory/memoryPerJob)))
}

// Spend only headroom left after budgeting full-sized jobs.
func (c Capacity) admissionLimit(light bool) int {
	n := c.Jobs()
	if light && !c.Pressure && c.CPUs >= n*cpusPerJob+2 && c.Memory >= uint64(n)*memoryPerJob+(2<<30) {
		return n + 1
	}
	return n
}
