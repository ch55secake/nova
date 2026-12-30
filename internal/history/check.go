package history

import (
	"context"
	"time"
)

func (s *Store) RecordCheck(key string, serial bool, elapsed time.Duration) error {
	_, err := s.db.Exec(`INSERT INTO check_timings VALUES(?,?,?,?)`, key, serial, time.Now().UnixNano(), elapsed)
	return err
}

func (s *Store) RecordGraphFailure(key string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO check_failures VALUES(?,?)`, key, time.Now().UnixNano())
	return err
}

// Do not keep exploring a failed split (for example a missing runtime on
// one lane). A successful explicit graph run ends the cooldown immediately.
func (s *Store) CheckCoolingDown(ctx context.Context, key string) (bool, error) {
	var cooling bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM check_failures f WHERE f.key=? AND failed_ns>=?
		AND NOT EXISTS (SELECT 1 FROM check_timings t WHERE t.key=f.key AND serial=0 AND ended_ns>failed_ns)
	)`, key, time.Now().Add(-30*time.Minute).UnixNano()).Scan(&cooling)
	return cooling, err
}

// Whole-plan time includes probes, staging, contention, duplicated compilation
// and cleanup. Summing parallel item durations would overstate that cost.
func (s *Store) CheckTiming(ctx context.Context, key string, serial bool) (time.Duration, int, error) {
	samples, err := scanDurations(ctx, s.db, `SELECT wall_ns FROM check_timings WHERE key=? AND serial=? AND ended_ns>=? ORDER BY ended_ns DESC LIMIT 9`, key, serial, time.Now().Add(-14*24*time.Hour).UnixNano())
	if err != nil || len(samples) == 0 {
		return 0, 0, err
	}
	return sampleMedian(samples), len(samples), nil
}
