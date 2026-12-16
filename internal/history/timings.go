package history

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// Timings are scoped to one checkout. Keep exact argument boundaries (including
// empty strings) and never include the workload key in scheduling diagnostics.
type timingKey struct{ dir, argv, builder, platform string }
type Timings map[timingKey][]sample
type sample struct{ total, execution time.Duration }

type Estimate struct {
	Total, Execution time.Duration
	Samples          int
}

// RecentTimings reads one bounded window for the whole batch, not one query
// per candidate. A restored artifact is not a sample of command execution.
func (s *Store) RecentTimings(ctx context.Context, root string, now time.Time) (Timings, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT dir,argv,builder,platform,total_ns,execution_ns
		FROM builds LEFT JOIN build_sessions ON build_id=builds.id
		WHERE root=? AND started_ns BETWEEN ? AND ? AND status='succeeded'
		AND execution_ns>0 AND total_ns>=execution_ns AND COALESCE(cache_hit,0)=0
		ORDER BY started_ns DESC, id DESC LIMIT 2048`, root, now.Add(-14*24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	timings := Timings{}
	for rows.Next() {
		var key timingKey
		var v sample
		if err := rows.Scan(&key.dir, &key.argv, &key.builder, &key.platform, &v.total, &v.execution); err != nil {
			return nil, err
		}
		if len(timings[key]) < 9 {
			timings[key] = append(timings[key], v)
		}
	}
	return timings, rows.Err()
}

func (t Timings) Estimate(dir string, argv []string, builder, platform string) Estimate {
	args, _ := json.Marshal(argv)
	samples := t[timingKey{dir, string(args), builder, platform}]
	if len(samples) < 3 {
		return Estimate{}
	}
	var total, execution []time.Duration
	for _, v := range samples {
		total = append(total, v.total)
		execution = append(execution, v.execution)
	}
	// Total already includes setup, queue, sync and retrieval. Summing phase
	// medians would lose their correlation and double-count overlapping work.
	return Estimate{Total: sampleMedian(total), Execution: sampleMedian(execution), Samples: len(samples)}
}

func sampleMedian(values []time.Duration) time.Duration {
	slices.Sort(values)
	lo, hi := values[(len(values)-1)/2], values[len(values)/2]
	return lo + (hi-lo)/2
}
