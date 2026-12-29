package history

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"
)

// Only enter pressure tracking after worker offers confirm saturation. A
// queued build in history alone could still be connecting to a free builder.
type Pressure struct {
	*Store
	id              int64
	provider, fleet string
}

func (s *Store) Waiting(ctx context.Context, id int64, provider, fleet string) (Pressure, error) {
	p := Pressure{s, id, provider, fleet}
	_, err := s.db.ExecContext(ctx, `INSERT INTO pressure(build_id,provider,fleet,queued_ns)
		SELECT id,?,?,? FROM builds WHERE id=? AND status='queued' AND pid IS NOT NULL`, provider, fleet, time.Now().UnixNano(), id)
	return p, err
}

// Demand counts only live waiters on the same permanent builder pair.
// The nth oldest waiter determines how long the threshold has been met.
func (p Pressure) Demand(ctx context.Context, n int) (int, time.Duration, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT pid,queued_ns FROM pressure JOIN builds ON builds.id=pressure.build_id
		WHERE provider=? AND fleet=? AND outcome='waiting' AND status='queued' AND pid IS NOT NULL
		ORDER BY queued_ns`, p.provider, p.fleet)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	var count int
	var sustained time.Duration
	for rows.Next() {
		var pid int
		var start int64
		if err := rows.Scan(&pid, &start); err != nil {
			return 0, 0, err
		}
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		count++
		if count == n {
			sustained = time.Since(time.Unix(0, start))
		}
	}
	return count, sustained, rows.Err()
}

// Defer cold starts for short jobs only when both estimates have samples.
// The independent maximum wait still applies.
func (p Pressure) Short(ctx context.Context) (bool, error) {
	median := func(query string, arg any) (time.Duration, error) {
		rows, err := p.db.QueryContext(ctx, query, arg)
		if err != nil {
			return 0, err
		}
		defer func() { _ = rows.Close() }()
		var samples []time.Duration
		for rows.Next() {
			var d time.Duration
			if err := rows.Scan(&d); err != nil {
				return 0, err
			}
			samples = append(samples, d)
		}
		if rows.Err() != nil || len(samples) < 3 {
			return 0, rows.Err()
		}
		return sampleMedian(samples), nil
	}
	provision, err := median(`SELECT provision_ns FROM pressure WHERE provider=? AND provision_ns>0 ORDER BY start_ns DESC LIMIT 9`, p.provider)
	if err != nil || provision == 0 {
		return false, err
	}
	work, err := median(`SELECT execution_ns FROM builds WHERE status='succeeded' AND execution_ns>0
		AND (root,dir,argv)=(SELECT root,dir,argv FROM builds WHERE id=?) ORDER BY id DESC LIMIT 9`, p.id)
	return work > 0 && work < provision, err
}

func (p Pressure) Trigger(reason string) error {
	_, err := p.db.Exec(`UPDATE pressure SET reason=? WHERE build_id=?`, reason, p.id)
	return err
}

// Capacity reads the cold-start history without entering the pressure queue
// or reserving a start. Failed attempts still consume the daily budget.
func (s *Store) Capacity(ctx context.Context, provider string, now time.Time) (time.Duration, int, error) {
	var starts int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pressure WHERE provider=? AND start_ns>=?`,
		provider, now.UTC().Truncate(24*time.Hour).UnixNano()).Scan(&starts)
	if err != nil {
		return 0, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT provision_ns FROM pressure WHERE provider=?
		AND start_ns BETWEEN ? AND ? AND provision_ns>0 AND outcome='won'
		ORDER BY start_ns DESC LIMIT 9`, provider, now.Add(-14*24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return 0, starts, err
	}
	defer func() { _ = rows.Close() }()
	var samples []time.Duration
	for rows.Next() {
		var d time.Duration
		if err := rows.Scan(&d); err != nil {
			return 0, starts, err
		}
		samples = append(samples, d)
	}
	if len(samples) < 3 {
		return 0, starts, rows.Err()
	}
	return sampleMedian(samples), starts, rows.Err()
}

// Called under the provider's lifecycle lock. Reserve a start before the
// hook: failed, cancelled and interrupted attempts all count against quota.
func (p Pressure) Start(ctx context.Context, limit int, now time.Time) error {
	result, err := p.db.ExecContext(ctx, `UPDATE pressure SET start_ns=? WHERE build_id=? AND start_ns IS NULL
		AND (SELECT count(*) FROM pressure WHERE provider=? AND start_ns>=?)<?`,
		now.UnixNano(), p.id, p.provider, now.UTC().Truncate(24*time.Hour).UnixNano(), limit)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return fmt.Errorf("automatic start budget unavailable (%d/day)", limit)
	}
	return err
}

func (p Pressure) Finish(outcome string, provision time.Duration) error {
	_, err := p.db.Exec(`UPDATE pressure SET outcome=?,provision_ns=? WHERE build_id=?`, outcome, provision, p.id)
	return err
}

type ScaleStats struct {
	Provider                                        string
	Waits, Pressure, MaxWait, Predicted             int
	Shared                                          int
	Starts, Wins, Reused, Errors, Limited, Deferred int
	Provision, CloudQueue, PermanentQueue           time.Duration
	Forecasts, Early, EarlyWins                     int
	Expected, Actual                                time.Duration
}

func (s *Store) ScaleStats(f Filter) ([]ScaleStats, error) {
	since := int64(0)
	if !f.Since.IsZero() {
		since = f.Since.UnixNano()
	}
	rows, err := s.db.Query(`SELECT provider,count(*),sum(reason IN ('pressure','shared pressure')),sum(reason='shared pressure'),sum(reason='max wait'),
		sum(outcome='would start'),count(start_ns),sum(outcome='won'),sum(outcome='won' AND start_ns IS NULL),
		sum(outcome='failed'),sum(outcome='limited'),sum(reason='short job'),
		coalesce(cast(avg(nullif(provision_ns,0)) AS INTEGER),0),
		coalesce(cast(avg(queue_ns) FILTER (WHERE outcome='won' AND status='succeeded') AS INTEGER),0),
		coalesce(cast(avg(queue_ns) FILTER (WHERE outcome!='won' AND status='succeeded') AS INTEGER),0),
		count(cold_ns),sum(reason='predictive' AND start_ns IS NOT NULL),sum(reason='predictive' AND outcome='won'),
		coalesce(cast(avg(expected) AS INTEGER),0),coalesce(cast(avg(actual) AS INTEGER),0)
		FROM (SELECT pressure.*,queue_ns,status,cold_ns,
			CASE WHEN status='succeeded' THEN CASE WHEN outcome!='won' THEN permanent_ns
				WHEN start_ns IS NOT NULL THEN cold_ns END END AS expected,
			CASE WHEN status='succeeded' AND cold_ns IS NOT NULL THEN started_ns+total_ns-
				CASE WHEN outcome!='won' THEN queued_ns ELSE start_ns END END AS actual
		FROM pressure JOIN builds ON builds.id=pressure.build_id
		LEFT JOIN pressure_predictions USING(build_id)
		WHERE started_ns>=? AND (?='' OR project=?) ORDER BY started_ns DESC LIMIT ?)
		GROUP BY provider ORDER BY provider`, since, f.Project, f.Project, f.Limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var stats []ScaleStats
	for rows.Next() {
		var v ScaleStats
		if err := rows.Scan(&v.Provider, &v.Waits, &v.Pressure, &v.Shared, &v.MaxWait, &v.Predicted, &v.Starts,
			&v.Wins, &v.Reused, &v.Errors, &v.Limited, &v.Deferred, &v.Provision, &v.CloudQueue,
			&v.PermanentQueue, &v.Forecasts, &v.Early, &v.EarlyWins, &v.Expected, &v.Actual); err != nil {
			return nil, err
		}
		stats = append(stats, v)
	}
	return stats, rows.Err()
}
