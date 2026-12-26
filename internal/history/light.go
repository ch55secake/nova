package history

import (
	"context"
	"encoding/json"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

// Borrow surplus capacity only after five cheap successes on the same
// primary replica. Missing data, pressure and failures reset eligibility.
func LightHint(ctx context.Context, r *build.Run, now time.Time) build.WorkspaceHint {
	var none build.WorkspaceHint
	ctx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	db, err := openReader()
	if err != nil || db == nil {
		return none
	}
	defer func() { _ = db.Close() }()
	args, _ := json.Marshal(r.Argv)
	rows, err := db.QueryContext(ctx, `SELECT b.status,a.generation,a.tools,u.usage
		FROM builds b LEFT JOIN build_usage u ON u.build_id=b.id
		LEFT JOIN build_affinity a ON a.build_id=b.id
		WHERE b.root=? AND b.dir=? AND b.argv=? AND b.workspace=? AND b.builder=?
		AND b.pid IS NULL AND b.started_ns BETWEEN ? AND ?
		ORDER BY b.started_ns DESC LIMIT 5`, r.Root, r.Dir, string(args), r.Workspace, r.Builder, now.Add(-7*24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return none
	}
	defer func() { _ = rows.Close() }()
	var hint build.WorkspaceHint
	for i := range 5 {
		var current build.WorkspaceHint
		var data []byte
		var status string
		if !rows.Next() || rows.Scan(&status, &current.Generation, &current.Tools, &data) != nil ||
			status != "succeeded" || current.Generation == "" || current.Tools == "" || i > 0 && current != hint {
			return none
		}
		var u build.Usage
		if json.Unmarshal(data, &u) != nil || u.Wall <= 0 || u.Wall > 2*time.Second || u.CPU <= 0 || u.CPU > u.Wall+10*time.Millisecond ||
			u.MaxRSS <= 0 || u.MaxRSS > 256<<20 || u.Pressure {
			return none
		}
		hint = current
	}
	return hint
}
