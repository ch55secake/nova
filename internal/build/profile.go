package build

import (
	"cmp"
	"errors"
	"slices"
	"time"
)

// Keep the wire and history format closed: there are no free-form labels,
// command lines, paths or attributes. Start is relative to worker execution.
type Span struct {
	ID       int           `json:"id"`
	Stage    string        `json:"stage"`
	Start    time.Duration `json:"start_ns"`
	Duration time.Duration `json:"duration_ns"`
	Estimate time.Duration `json:"estimate_ns,omitempty"`
	Parent   int           `json:"parent,omitempty"`
	After    []int         `json:"after"` // nil: unknown; []: declared root
}

type Timing struct {
	Covered  time.Duration
	Path     []int
	Critical time.Duration
}

const MaxSpans = 4096

// Analyze sorts the spans in timeline order. Containment is not dependency:
// only explicit finish-to-start edges contribute to the longest path.
func Analyze(spans []Span, execution time.Duration) (Timing, error) {
	var report Timing
	if len(spans) > MaxSpans {
		return Timing{}, errors.New("too many spans")
	}
	byID := make(map[int]Span, len(spans))
	for _, s := range spans {
		switch s.Stage {
		case "setup", "generate", "build", "compile", "link", "lint", "test", "package", "other":
		default:
			return Timing{}, errors.New("unsupported stage")
		}
		if s.ID <= 0 || byID[s.ID].ID != 0 || s.Start < 0 || s.Duration <= 0 || s.Start > execution-s.Duration || s.Estimate < 0 {
			return Timing{}, errors.New("invalid span ID or duration")
		}
		byID[s.ID] = s
	}
	slices.SortFunc(spans, func(a, b Span) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.ID, b.ID))
	})
	type chain struct {
		cost time.Duration
		prev int
	}
	paths := make(map[int]chain, len(spans))
	var end time.Duration
	var last int
	for _, s := range spans {
		finish := s.Start + s.Duration
		if finish > end {
			report.Covered += finish - max(end, s.Start)
			end = finish
		}
		if s.Parent != 0 {
			parent, ok := byID[s.Parent]
			if !ok || parent.Start > s.Start || parent.Start+parent.Duration < finish || parent.Duration == s.Duration {
				return Timing{}, errors.New("parent must strictly contain child")
			}
		}
		if s.After == nil {
			continue
		}
		var best chain
		for _, id := range s.After {
			prev, ok := paths[id]
			if !ok || byID[id].Start+byID[id].Duration > s.Start {
				return Timing{}, errors.New("dependency must declare its ordering and finish before the span")
			}
			if prev.cost > best.cost {
				best = chain{prev.cost, id}
			}
		}
		best.cost += s.Duration
		paths[s.ID] = best
		if best.cost > report.Critical {
			report.Critical, last = best.cost, s.ID
		}
	}
	for last != 0 {
		report.Path = append(report.Path, last)
		last = paths[last].prev
	}
	slices.Reverse(report.Path)
	return report, nil
}
