package worker

import "testing"

func TestAutomaticJobs(t *testing.T) {
	for _, tc := range []struct {
		capacity Capacity
		want     int
	}{
		{Capacity{CPUs: 10, Memory: 16 << 30}, 2},
		{Capacity{CPUs: 32, Memory: 64 << 30}, 8},
		{Capacity{CPUs: 32, Memory: 18 << 30}, 3},
		{Capacity{CPUs: 32, Memory: 64 << 30, Pressure: true}, 1},
		{Capacity{CPUs: 2, Memory: 2 << 30}, 1},
		{Capacity{CPUs: 16}, 1},
	} {
		if got := tc.capacity.Jobs(); got != tc.want {
			t.Errorf("capacity %+v: got %d jobs, want %d", tc.capacity, got, tc.want)
		}
	}
}
