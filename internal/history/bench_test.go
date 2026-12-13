package history

import (
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

func TestBenchmarkBaseline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	r := build.Run{Builder: "one", Argv: []string{"cargo", "build"}, Bench: &build.Benchmark{Toolchain: "v1"}}
	r.Bench.Samples[0] = []time.Duration{time.Second}
	record := func(want int) {
		t.Helper()
		r.ID++
		prev, err := s.RecordBenchmark(&r)
		if err != nil || len(prev[0]) != want {
			t.Fatalf("previous %v: %v", prev, err)
		}
	}
	record(0)
	r.Bench.Toolchain = "v2"
	record(0)
	r.Builder = "two"
	record(0)
	r.Argv = []string{"cargo", "test"}
	record(0)
	r.Argv = []string{"cargo", "build"}
	record(1)
}
