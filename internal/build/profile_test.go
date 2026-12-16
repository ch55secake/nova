package build

import (
	"slices"
	"testing"
	"time"
)

func TestParallelProfile(t *testing.T) {
	spans := []Span{
		{ID: 5, Stage: "test", Start: 12, Duration: 2, After: []int{4}},
		{ID: 1, Stage: "build", Duration: 10},
		{ID: 2, Stage: "compile", Duration: 6, Parent: 1, After: []int{}},
		{ID: 3, Stage: "compile", Start: 2, Duration: 5, Parent: 1, After: []int{}, Estimate: 99},
		{ID: 4, Stage: "link", Start: 7, Duration: 3, Parent: 1, After: []int{3, 2}},
	}
	got, err := Analyze(spans, 15)
	if err != nil || got.Covered != 12 || got.Critical != 11 || !slices.Equal(got.Path, []int{2, 4, 5}) {
		t.Fatalf("parallel timeline: %+v, %v", got, err)
	}
	for i := range spans {
		spans[i].After = nil
	}
	got, err = Analyze(spans, 15)
	if err != nil || got.Path != nil || got.Covered != 12 {
		t.Fatalf("unknown order: %+v, %v", got, err)
	}
}

func TestInvalidProfile(t *testing.T) {
	for _, s := range []Span{
		{ID: 1, Stage: "test", Duration: 1},
		{ID: 2, Stage: "test", Start: 1, Duration: time.Duration(1<<63 - 1)},
		{ID: 2, Stage: "test", Duration: 1, After: []int{1}},
		{ID: 2, Stage: "test", Duration: 1, After: []int{3}},
		{ID: 2, Stage: "test", Start: 2, Duration: 1, Parent: 1},
		{ID: 2, Stage: "secret", Duration: 1},
	} {
		if _, err := Analyze([]Span{{ID: 1, Stage: "build", Duration: 2, After: []int{}}, s}, 3); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}
