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
	broader := false
	find := func(c Candidate, primary bool) affinitySamples {
		s := samplesFor(ctx, db, c, r, string(args), now, primary)
		if len(s.work) >= 3 || offline || r.RepositoryID == "" {
			return s
		}
		broader = true
		return repositorySamples(ctx, db, c, r, string(args), now)
	}
	p := find(primary, true)
	if len(p.work) < 3 {
		return a
	}
	f := find(fallback, false)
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
	margin := 500 * time.Millisecond
	if broader {
		limit = min(limit, 500*time.Millisecond)
		margin = max(time.Second, a.FallbackCost/10)
	}
	if saving < margin || a.Queue > limit {
		a.Reason = "idle fallback favored after queue and sync costs"
		return a
	}
	a.Limit = limit
	a.Reason = "recent workspace likely faster after queue and sync costs"
	if broader {
		a.Reason = "repository timings favor an existing primary replica"
	}
	return a
}

// Broaden timing evidence only. Other worktrees have their own generations;
// for this worktree an evicted replica is never evidence of a warm workspace.
func repositorySamples(ctx context.Context, db *sql.DB, c Candidate, r *build.Run, argv string, now time.Time) affinitySamples {
	rows, err := db.QueryContext(ctx, `SELECT sync_ns+execution_ns,queue_ns FROM build_usage u
		JOIN builds b ON b.id=u.build_id JOIN build_affinity a ON a.build_id=b.id
		LEFT JOIN build_sessions s ON s.build_id=b.id
		WHERE u.repository=? AND dir=? AND argv=? AND builder=? AND platform=? AND tools=?
		AND status='succeeded' AND execution_ns>0 AND COALESCE(cache_hit,0)=0
		AND length(workspace)=64 AND generation<>'' AND cold=?
		AND (root<>? OR (workspace=? AND (cold OR generation=?)))
		AND started_ns BETWEEN ? AND ? ORDER BY started_ns DESC LIMIT 9`,
		r.RepositoryID, r.Dir, argv, c.Name, c.Platform, c.Hint.Tools, c.Hint.Generation == "",
		r.Root, r.Workspace, c.Hint.Generation, now.Add(-7*24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return affinitySamples{}
	}
	defer func() { _ = rows.Close() }()
	var s affinitySamples
	for rows.Next() {
		var work, queue time.Duration
		if rows.Scan(&work, &queue) != nil {
			return affinitySamples{}
		}
		s.work = append(s.work, work)
		s.queue = append(s.queue, queue)
	}
	if rows.Err() != nil || len(s.work) < 5 {
		return affinitySamples{}
	}
	return s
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
