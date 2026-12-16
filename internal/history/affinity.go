package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

type Candidate struct {
	Name, Platform string
	Hint           build.WorkspaceHint
}

type affinitySamples struct {
	work, queue []time.Duration
}

// At decision time the fallback is reserved. Its queue and both SSH setup
// costs are sunk; only the primary can incur further waiting.
func Forecast(ctx context.Context, r *build.Run, primary, fallback Candidate, now time.Time) *build.Affinity {
	a := &build.Affinity{Primary: primary.Name, Fallback: fallback.Name, Reason: "insufficient recent workspace evidence"}
	if strings.HasPrefix(primary.Name, "ephemeral:") || strings.HasPrefix(fallback.Name, "ephemeral:") {
		a.Reason = "provider leases are not reusable routing evidence"
		return a
	}
	// Offline explain has no live identities and must never create history.
	offline := r.Workspace == ""
	if !offline && (primary.Hint.Generation == "" || primary.Hint.Tools == "" || fallback.Hint.Tools == "") {
		a.Reason = "workspace or tool identity unavailable"
		return a
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	db, err := openReader()
	if err != nil || db == nil {
		return a
	}
	defer func() { _ = db.Close() }()
	args, _ := json.Marshal(r.Argv)
	p := samplesFor(ctx, db, primary, r, string(args), now, true)
	if len(p.work) < 3 {
		return a
	}
	f := samplesFor(ctx, db, fallback, r, string(args), now, false)
	if len(f.work) < 3 {
		return a
	}
	a.Queue = sampleMedian(p.queue)
	a.PrimaryCost = sampleMedian(p.work)
	a.FallbackCost = sampleMedian(f.work)
	saving := a.FallbackCost - a.PrimaryCost
	// Leave a margin for estimate error, and never park an available
	// fallback indefinitely even for a very expensive cold build.
	limit := min(2*time.Second, saving/2)
	if saving < 500*time.Millisecond || a.Queue > limit {
		a.Reason = "idle fallback favored after queue and sync costs"
		return a
	}
	a.Limit = limit
	a.Reason = "recent workspace likely faster after queue and sync costs"
	return a
}

func samplesFor(ctx context.Context, db *sql.DB, c Candidate, r *build.Run, argv string, now time.Time, primary bool) affinitySamples {
	rows, err := db.QueryContext(ctx, `SELECT platform,workspace,revision,tools,generation,cold,queue_ns,sync_ns,execution_ns
		FROM builds b JOIN build_affinity a ON a.build_id=b.id
		LEFT JOIN build_sessions s ON s.build_id=b.id
		WHERE root=? AND dir=? AND argv=? AND builder=? AND status='succeeded'
		AND started_ns BETWEEN ? AND ? AND execution_ns>0 AND COALESCE(cache_hit,0)=0
		ORDER BY started_ns DESC LIMIT 32`, r.Root, r.Dir, argv, c.Name, now.Add(-24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return affinitySamples{}
	}
	defer func() { _ = rows.Close() }()
	var samples, coldSamples affinitySamples
	for rows.Next() {
		var platform, workspace, revision, tools, gen string
		var cold bool
		var queue, syncTime, execution time.Duration
		if err := rows.Scan(&platform, &workspace, &revision, &tools, &gen, &cold, &queue, &syncTime, &execution); err != nil {
			return affinitySamples{}
		}
		if tools == "" || gen == "" || len(workspace) != 64 || r.Workspace != "" && workspace != r.Workspace {
			continue
		}
		if r.Workspace == "" && c.Hint.Tools == "" {
			c.Hint = build.WorkspaceHint{Tools: tools, Generation: gen}
			if c.Platform == "" {
				c.Platform = platform
			}
		}
		if c.Platform != platform || c.Hint.Tools != tools {
			continue
		}
		if r.Workspace != "" && revision != r.Head {
			continue
		}
		if c.Hint.Generation != "" && (gen != c.Hint.Generation || cold) {
			continue
		}
		work := syncTime + execution
		if cold && len(coldSamples.work) < 9 {
			coldSamples.work = append(coldSamples.work, work)
		}
		if len(samples.work) < 9 {
			samples.work = append(samples.work, work)
			samples.queue = append(samples.queue, queue)
		}
	}
	if rows.Err() != nil {
		return affinitySamples{}
	}
	if !primary && c.Hint.Generation == "" && len(coldSamples.work) >= 3 {
		return coldSamples
	}
	return samples
}
