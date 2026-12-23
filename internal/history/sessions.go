package history

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

// SessionID is stable across directory changes. Never persist the original
// environment value, which is supplied by the calling process.
func SessionID() string {
	for _, source := range []struct{ name, key string }{
		{"opencode", "OPENCODE_SESSION_ID"},
		{"codex", "CODEX_THREAD_ID"},
		{"antigravity", "ANTIGRAVITY_CONVERSATION_ID"},
	} {
		if id := os.Getenv(source.key); id != "" {
			return fmt.Sprintf("%s:%.6x", source.name, sha256.Sum256([]byte(id)))
		}
	}
	return ""
}

// RecordLocal records a decision, not a result: the shim replaces itself
// with the local tool. Neither arguments nor output are collected.
func RecordLocal(session, root, tool, status string) error {
	s, err := Open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	_, err = s.db.Exec(`INSERT INTO local_routes(started_ns,session,root,project,tool,status)
		VALUES(?,?,?,?,?,?)`, time.Now().UnixNano(), session, root, filepath.Base(root), tool, status)
	return err
}

type Observation struct {
	build.Run
	Active bool
	Tool   string
}

// Observations never initializes, migrates or repairs the database. Each
// refresh takes a new WAL snapshot, including while a build is writing.
func Observations(f Filter, live bool) ([]Observation, error) {
	if f.Limit < 1 {
		return nil, fmt.Errorf("--limit must be positive")
	}
	db, err := openReader()
	if err != nil || db == nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return observations(db, f, live)
}

func openReader() (*sql.DB, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, ".nova", "history.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	return sql.Open("sqlite", u.String()+"?mode=ro&_pragma=busy_timeout(1000)")
}

// LastPlatform is a hint, not a capability check. A registration can change
// machines or be reused after a previous build.
func LastPlatform(builder string) string {
	db, err := openReader()
	if err != nil || db == nil {
		return ""
	}
	defer func() { _ = db.Close() }()
	var platform string
	if err := db.QueryRow(`SELECT platform FROM builds WHERE builder=? AND platform<>'' ORDER BY id DESC LIMIT 1`, builder).Scan(&platform); err != nil {
		return ""
	}
	return platform
}

func observations(db *sql.DB, f Filter, live bool) ([]Observation, error) {
	var tables int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('builds','build_sessions','local_routes')`).Scan(&tables); err != nil {
		return nil, err
	}
	if tables == 0 {
		return nil, nil
	}
	// Older versions have builds but no attribution. Never infer a session
	// from a worktree, PID, command line or timestamp.
	source, metadata := "builds", "'legacy', NULL"
	if tables == 3 {
		source += " LEFT JOIN build_sessions ON builds.id=build_sessions.build_id"
		metadata = "coalesce(session,'legacy'), cache_hit"
	}
	query := `SELECT id, started_ns, pid, project, root, builder, status,
		queue_ns, execution_ns, total_ns, '', ` + metadata + ` FROM ` + source + ` WHERE 1=1`
	var args []any
	if !f.Since.IsZero() {
		query += " AND started_ns>=?"
		args = append(args, f.Since.UnixNano())
	}
	if f.Project != "" {
		query += " AND project=?"
		args = append(args, f.Project)
	}
	if f.Builder != "" {
		query += " AND builder=?"
		args = append(args, f.Builder)
	}
	if len(f.Argv) != 0 {
		argv, err := json.Marshal(f.Argv)
		if err != nil {
			return nil, err
		}
		query += " AND argv=?"
		args = append(args, string(argv))
	}
	if live {
		query += " AND pid IS NOT NULL"
	} else if tables == 3 && f.Builder == "" && len(f.Argv) == 0 {
		query += ` UNION ALL SELECT 0, started_ns, NULL, project, root, '', status,
			0, 0, 0, tool, session, NULL FROM local_routes WHERE 1=1`
		if !f.Since.IsZero() {
			query += " AND started_ns>=?"
			args = append(args, f.Since.UnixNano())
		}
		if f.Project != "" {
			query += " AND project=?"
			args = append(args, f.Project)
		}
	}
	query += " ORDER BY started_ns DESC, id DESC"
	if !live {
		query += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []Observation
	for rows.Next() {
		var r Observation
		var started int64
		var pid *int
		if err := rows.Scan(&r.ID, &started, &pid, &r.Project, &r.Root, &r.Builder, &r.Status,
			&r.Queue, &r.Execution, &r.Total, &r.Tool, &r.Session, &r.CacheHit); err != nil {
			return nil, err
		}
		r.Started = time.Unix(0, started)
		if r.Session == "" {
			r.Session = "unknown"
		}
		if pid != nil {
			if errors.Is(syscall.Kill(*pid, 0), syscall.ESRCH) {
				if live {
					continue
				}
				r.Status = "interrupted"
			} else {
				r.Active = true
				elapsed := time.Since(r.Started)
				phase := max(0, elapsed-r.Total)
				switch r.Status {
				case build.Queued:
					r.Queue = phase
				case build.Running:
					r.Execution = phase
				}
				r.Total = elapsed
			}
		}
		result = append(result, r)
		if len(result) == f.Limit {
			break
		}
	}
	return result, rows.Err()
}
