package history

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// Prefer this checkout. Keep exact argument boundaries (including
// empty strings) and never include the workload key in scheduling diagnostics.
type timingKey struct{ dir, argv, builder, platform string }
type Timings map[timingKey][]sample
type sample struct {
	total, execution, transfer time.Duration
	linked                     bool
}

type Estimate struct {
	Linked           bool
	Total, Execution time.Duration
	Transfer, Cold   time.Duration
	Samples          int
}

// RecentTimings reads one bounded window for the whole batch, not one query
// per candidate. A restored artifact is not a sample of command execution.
func (s *Store) RecentTimings(ctx context.Context, root, repository string, now time.Time) (Timings, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT root<>?,dir,argv,builder,platform,total_ns,execution_ns,sync_ns+retrieval_ns
		FROM builds LEFT JOIN build_sessions ON build_sessions.build_id=builds.id
		LEFT JOIN build_usage ON build_usage.build_id=builds.id
		WHERE (root=? OR (?<>'' AND repository=?)) AND started_ns BETWEEN ? AND ? AND status='succeeded'
		AND execution_ns>0 AND total_ns>=execution_ns AND COALESCE(cache_hit,0)=0
		ORDER BY started_ns DESC, id DESC LIMIT 2048`, root, root, repository, repository, now.Add(-14*24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	timings := Timings{}
	linked := Timings{}
	for rows.Next() {
		var key timingKey
		var v sample
		if err := rows.Scan(&v.linked, &key.dir, &key.argv, &key.builder, &key.platform, &v.total, &v.execution, &v.transfer); err != nil {
			return nil, err
		}
		bucket := timings
		if v.linked {
			bucket = linked
		}
		if len(bucket[key]) < 9 {
			bucket[key] = append(bucket[key], v)
		}
	}
	for key, samples := range linked {
		if len(timings[key]) < 3 && len(samples) >= 5 {
			timings[key] = samples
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
	var total, execution, transfer []time.Duration
	for _, v := range samples {
		total = append(total, v.total)
		execution = append(execution, v.execution)
		transfer = append(transfer, v.transfer)
	}
	// Total already includes setup, queue, sync and retrieval. Summing phase
	// medians would lose their correlation and double-count overlapping work.
	median := sampleMedian(execution)
	// A high-water execution spread is a conservative cold-work proxy,
	// not evidence that a specific build missed a compiler cache.
	return Estimate{Linked: samples[0].linked, Total: sampleMedian(total), Execution: median, Samples: len(samples),
		Transfer: sampleMedian(transfer), Cold: execution[len(execution)-1] - median}
}

func sampleMedian(values []time.Duration) time.Duration {
	slices.Sort(values)
	lo, hi := values[(len(values)-1)/2], values[len(values)/2]
	return lo + (hi-lo)/2
}
