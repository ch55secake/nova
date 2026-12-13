package history

import (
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
	"modernc.org/sqlite"
	"modernc.org/sqlite/lib"
)

type Store struct {
	db *sql.DB
}

func Open() (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, ".nova", "history.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !os.IsExist(err) {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=busy_timeout(1000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Simultaneous first opens can race to switch journal mode. SQLite
	// bypasses busy_timeout when promoting a shared lock would deadlock.
	deadline := time.Now().Add(time.Second)
	for {
		_, err = db.Exec(schema)
		e, ok := errors.AsType[*sqlite.Error](err)
		if !ok || e.Code() != sqlite3.SQLITE_BUSY || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err == nil {
		err = recoverInterrupted(db)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

const schema = `
	PRAGMA journal_mode=WAL;
	PRAGMA synchronous=NORMAL;
	CREATE TABLE IF NOT EXISTS builds (
		id INTEGER PRIMARY KEY, started_ns INTEGER NOT NULL, pid INTEGER,
		project TEXT, root TEXT, dir TEXT, workspace TEXT, builder TEXT, platform TEXT,
		branch TEXT, revision TEXT, dirty INTEGER, argv TEXT,
		status TEXT, failed_phase TEXT, exit_code INTEGER,
		queue_ns INTEGER, sync_ns INTEGER, execution_ns INTEGER, retrieval_ns INTEGER, total_ns INTEGER,
		upload_files INTEGER, upload_bytes INTEGER, download_files INTEGER, download_bytes INTEGER,
		artifacts TEXT
	);
	CREATE INDEX IF NOT EXISTS by_project ON builds(project, id);
	CREATE INDEX IF NOT EXISTS by_builder ON builds(builder, id);
	CREATE INDEX IF NOT EXISTS active ON builds(pid) WHERE pid IS NOT NULL;
`

func (s *Store) Close() error { return s.db.Close() }

// A hard-killed CLI cannot commit its final result. Check only active
// writers, and never overwrite a run that finished during the check.
func recoverInterrupted(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, pid FROM builds WHERE pid IS NOT NULL`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var stale []int64
	for rows.Next() {
		var id int64
		var pid int
		if err := rows.Scan(&id, &pid); err != nil {
			return err
		}
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			stale = append(stale, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range stale {
		if _, err := db.Exec(`UPDATE builds SET failed_phase = status, status = 'interrupted', pid = NULL
			WHERE id = ? AND pid IS NOT NULL`, id); err != nil {
			return err
		}
	}
	return nil
}

const columns = `id, started_ns, pid, project, root, dir, workspace, builder, platform,
	branch, revision, dirty, argv, status, failed_phase, exit_code,
	queue_ns, sync_ns, execution_ns, retrieval_ns, total_ns,
	upload_files, upload_bytes, download_files, download_bytes, artifacts`

// Save uses short autocommit writes; no database lock spans a network call.
func (s *Store) Save(r *build.Run) error {
	var pid any
	switch r.Status {
	case build.Preparing, build.Queued, build.Syncing, build.Running, build.Retrieving:
		pid = os.Getpid()
	}
	argv, err := json.Marshal(r.Argv)
	if err != nil {
		return err
	}
	artifacts, err := json.Marshal(r.Artifacts)
	if err != nil {
		return err
	}
	result, err := s.db.Exec(`INSERT OR REPLACE INTO builds (`+columns+`)
		VALUES (NULLIF(?,0),?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Started.UnixNano(), pid, r.Project, r.Root, r.Dir, r.Workspace, r.Builder, r.Platform,
		r.Branch, r.Head, r.Dirty, string(argv), r.Status, r.FailedPhase, r.ExitCode,
		r.Queue, r.Sync, r.Execution, r.Retrieval, r.Total,
		r.Upload.Files, r.Upload.Bytes, r.Download.Files, r.Download.Bytes, string(artifacts))
	if err != nil {
		return err
	}
	if r.ID == 0 {
		r.ID, err = result.LastInsertId()
	}
	return err
}

type Filter struct {
	Project string
	Builder string
	Argv    []string
	Limit   int
}

func (s *Store) List(filter Filter) ([]build.Run, error) {
	query := `SELECT ` + columns + ` FROM builds WHERE 1 = 1`
	var args []any
	if filter.Project != "" {
		query += ` AND project = ?`
		args = append(args, filter.Project)
	}
	if filter.Builder != "" {
		query += ` AND builder = ?`
		args = append(args, filter.Builder)
	}
	if len(filter.Argv) > 0 {
		argv, err := json.Marshal(filter.Argv)
		if err != nil {
			return nil, err
		}
		query += ` AND argv = ?`
		args = append(args, string(argv))
	}
	rows, err := s.db.Query(query+` ORDER BY id DESC LIMIT ?`, append(args, filter.Limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var runs []build.Run
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

func (s *Store) Get(id int64) (build.Run, error) {
	r, err := scan(s.db.QueryRow(`SELECT `+columns+` FROM builds WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("build %d not found", id)
	}
	return r, err
}

func scan(row interface{ Scan(...any) error }) (build.Run, error) {
	var r build.Run
	var started int64
	var pid *int
	var argv, artifacts []byte
	err := row.Scan(&r.ID, &started, &pid, &r.Project, &r.Root, &r.Dir, &r.Workspace, &r.Builder, &r.Platform,
		&r.Branch, &r.Head, &r.Dirty, &argv, &r.Status, &r.FailedPhase, &r.ExitCode,
		&r.Queue, &r.Sync, &r.Execution, &r.Retrieval, &r.Total,
		&r.Upload.Files, &r.Upload.Bytes, &r.Download.Files, &r.Download.Bytes, &artifacts)
	if err != nil {
		return r, err
	}
	r.Started = time.Unix(0, started)
	if err := json.Unmarshal(argv, &r.Argv); err != nil {
		return r, err
	}
	if err := json.Unmarshal(artifacts, &r.Artifacts); err != nil {
		return r, err
	}
	if pid != nil {
		r.Total = time.Since(r.Started)
	}
	return r, nil
}
