package history

import (
	"context"
	"time"
)

func (s *Store) RecordCheck(key string, serial bool, elapsed time.Duration) error {
	_, err := s.db.Exec(`INSERT INTO check_timings VALUES(?,?,?,?)`, key, serial, time.Now().UnixNano(), elapsed)
	return err
}

// Whole-plan time includes probes, staging, contention, duplicated compilation
// and cleanup. Summing parallel item durations would overstate that cost.
func (s *Store) CheckTiming(ctx context.Context, key string, serial bool) (time.Duration, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT wall_ns FROM check_timings WHERE key=? AND serial=? AND ended_ns>=? ORDER BY ended_ns DESC LIMIT 9`, key, serial, time.Now().Add(-14*24*time.Hour).UnixNano())
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	var samples []time.Duration
	for rows.Next() {
		var d time.Duration
		if err := rows.Scan(&d); err != nil {
			return 0, 0, err
		}
		samples = append(samples, d)
	}
	if err := rows.Err(); err != nil || len(samples) == 0 {
		return 0, 0, err
	}
	return sampleMedian(samples), len(samples), nil
}
