package history

import (
	"context"
	"slices"
	"time"
)

// Prediction compares the remaining time from confirmed contention with
// the time from a cold request. Neither includes the original SSH probes.
type Prediction struct {
	Permanent, Cold time.Duration
	queue, ready    time.Duration
}

func (p Prediction) Earlier(elapsed time.Duration) bool {
	// A faster finish alone isn't enough: the VM must also win admission.
	margin := elapsed + time.Second
	return p.ready > 0 && p.ready+margin < p.queue && p.Cold+margin < p.Permanent
}

// Predict is optional evidence, never a prerequisite for normal overflow.
// A cold win measures request-to-sync (including worker setup), not just
// provider API time. Keep provider and workload samples separate: cold
// starts are rare, but warm reservations also measure VM execution cost.
func (p Pressure) Predict(ctx context.Context, platform string, now time.Time) Prediction {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	defer cancel()
	since := now.Add(-14 * 24 * time.Hour).UnixNano()
	starts, err := p.db.QueryContext(ctx, `SELECT max(provision_ns,
		started_ns+total_ns-start_ns-sync_ns-execution_ns-retrieval_ns)
		FROM pressure JOIN builds ON builds.id=pressure.build_id
		WHERE provider=? AND platform=? AND outcome='won' AND status='succeeded'
		AND start_ns BETWEEN ? AND ? AND provision_ns>0 ORDER BY start_ns DESC LIMIT 9`,
		p.provider, platform, since, now.UnixNano())
	if err != nil {
		return Prediction{}
	}
	defer func() { _ = starts.Close() }()
	var boot []time.Duration
	for starts.Next() {
		var d time.Duration
		if starts.Scan(&d) != nil {
			return Prediction{}
		}
		boot = append(boot, d)
	}
	if starts.Err() != nil || len(boot) < 3 {
		return Prediction{}
	}
	var queue, finish, work []time.Duration
	rows, err := p.db.QueryContext(ctx, `SELECT outcome,started_ns+total_ns-queued_ns,
		sync_ns+execution_ns+retrieval_ns FROM pressure JOIN builds ON builds.id=pressure.build_id
		WHERE provider=? AND fleet=? AND queued_ns BETWEEN ? AND ? AND status='succeeded'
		AND execution_ns>0 AND (outcome!='won' OR platform=?)
		AND (root,dir,argv)=(SELECT root,dir,argv FROM builds WHERE id=?)
		ORDER BY queued_ns DESC LIMIT 64`, p.provider, p.fleet, since, now.UnixNano(), platform, p.id)
	if err != nil {
		return Prediction{}
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var outcome string
		var total, cost time.Duration
		if rows.Scan(&outcome, &total, &cost) != nil {
			return Prediction{}
		}
		if outcome == "won" {
			if len(work) < 9 {
				work = append(work, cost)
			}
		} else if len(queue) < 9 && total >= cost {
			queue = append(queue, total-cost)
			finish = append(finish, total)
		}
	}
	if rows.Err() != nil || len(queue) < 3 || len(work) < 3 {
		return Prediction{}
	}
	// Favor permanent builders: lower quartile of observed waits and
	// finishes versus upper quartile of startup plus high-water VM work.
	slices.Sort(queue)
	slices.Sort(finish)
	slices.Sort(boot)
	ready := boot[len(boot)-1-len(boot)/4]
	v := Prediction{queue: queue[len(queue)/4], ready: ready,
		Permanent: finish[len(finish)/4], Cold: ready + slices.Max(work)}
	if _, err := p.db.ExecContext(ctx, `INSERT INTO pressure_predictions VALUES(?,?,?)`, p.id, v.Permanent, v.Cold); err != nil {
		return Prediction{}
	}
	return v
}
