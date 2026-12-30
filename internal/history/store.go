package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
	CREATE TABLE IF NOT EXISTS benchmarks (
		id INTEGER PRIMARY KEY, workload TEXT NOT NULL, samples TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS by_workload ON benchmarks(workload,id);
	CREATE TABLE IF NOT EXISTS check_timings (
		key TEXT NOT NULL, serial INTEGER NOT NULL, ended_ns INTEGER NOT NULL, wall_ns INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS by_check ON check_timings(key,serial,ended_ns);
	CREATE TABLE IF NOT EXISTS check_failures (
		key TEXT PRIMARY KEY, failed_ns INTEGER NOT NULL
	);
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
	CREATE INDEX IF NOT EXISTS by_root_started ON builds(root, started_ns);
	CREATE INDEX IF NOT EXISTS by_builder ON builds(builder, id);
	CREATE INDEX IF NOT EXISTS active ON builds(pid) WHERE pid IS NOT NULL;
	CREATE TABLE IF NOT EXISTS build_profiles (
		build_id INTEGER PRIMARY KEY, spans TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS build_usage (
		build_id INTEGER PRIMARY KEY, repository TEXT NOT NULL, usage TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS usage_repository ON build_usage(repository, build_id);
	CREATE TABLE IF NOT EXISTS shared_results (
		build_id INTEGER PRIMARY KEY, result TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS build_admissions (
		build_id INTEGER PRIMARY KEY, attempts TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS build_affinity (
		build_id INTEGER PRIMARY KEY, tools TEXT NOT NULL, generation TEXT NOT NULL,
		cold INTEGER NOT NULL, decision TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS build_sessions (
		build_id INTEGER PRIMARY KEY, session TEXT NOT NULL, cache_hit INTEGER
	);
	CREATE TABLE IF NOT EXISTS local_routes (
		id INTEGER PRIMARY KEY, started_ns INTEGER NOT NULL, session TEXT NOT NULL,
		root TEXT NOT NULL, project TEXT NOT NULL, tool TEXT NOT NULL, status TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS recent_routes ON local_routes(started_ns);
	CREATE INDEX IF NOT EXISTS recent_builds ON builds(started_ns);
	CREATE TABLE IF NOT EXISTS pressure (
		build_id INTEGER PRIMARY KEY, provider TEXT NOT NULL, fleet TEXT NOT NULL,
		queued_ns INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '',
		start_ns INTEGER, provision_ns INTEGER, outcome TEXT NOT NULL DEFAULT 'waiting'
	);
	CREATE INDEX IF NOT EXISTS pressure_pool ON pressure(provider, fleet, outcome);
	CREATE INDEX IF NOT EXISTS pressure_starts ON pressure(provider,start_ns);
	CREATE TABLE IF NOT EXISTS pressure_predictions (
		build_id INTEGER PRIMARY KEY, permanent_ns INTEGER NOT NULL, cold_ns INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS export_projects (
		repository TEXT PRIMARY KEY, alias TEXT NOT NULL, builders INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS export_queue (
		build_id INTEGER PRIMARY KEY, repository TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS export_pending ON export_queue(repository,build_id);
	CREATE TABLE IF NOT EXISTS export_failures (
		repository TEXT PRIMARY KEY, since_ms INTEGER NOT NULL, attempts INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS export_tasks (
		build_id INTEGER PRIMARY KEY, task TEXT NOT NULL
	);
	CREATE TRIGGER IF NOT EXISTS forget_export_task AFTER DELETE ON export_queue
	BEGIN DELETE FROM export_tasks WHERE build_id=OLD.build_id; END;
	CREATE TABLE IF NOT EXISTS export_names (
		repository TEXT PRIMARY KEY, alias TEXT NOT NULL
	);
`

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) RecordBenchmark(r *build.Run) ([3][]time.Duration, error) {
	b := r.Bench
	key, err := json.Marshal([]any{r.Root, r.Dir, r.Builder, r.Platform, r.Argv, b.Edit, b.Probe, b.Toolchain, b.TargetEnv})
	var prev [3][]time.Duration
	if err != nil {
		return prev, err
	}
	var raw string
	err = s.db.QueryRow("SELECT samples FROM benchmarks WHERE workload=? ORDER BY id DESC LIMIT 1", string(key)).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &prev)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return prev, err
	}
	data, err := json.Marshal(b.Samples)
	if err != nil {
		return prev, err
	}
	_, err = s.db.Exec("INSERT INTO benchmarks VALUES(?,?,?)", r.ID, string(key), string(data))
	return prev, err
}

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

// Save uses short writes; no database lock spans a network call.
func (s *Store) Save(r *build.Run) error {
	return s.save(r, nil)
}

func (s *Store) save(r *build.Run, onFinish func(*sql.Tx, int64) error) error {
	var pid any
	switch r.Status {
	case build.Preparing, build.Queued, build.Syncing, build.Running, build.Retrieving:
		pid = os.Getpid()
	}
	command := r.Argv
	if r.Bench != nil {
		command = append([]string{"nova", "bench", "--"}, command...)
	}
	argv, err := json.Marshal(command)
	if err != nil {
		return err
	}
	artifacts, err := json.Marshal(r.Artifacts)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.Exec(`INSERT OR REPLACE INTO builds (`+columns+`)
		VALUES (NULLIF(?,0),?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Started.UnixNano(), pid, r.Project, r.Root, r.Dir, r.Workspace, r.Builder, r.Platform,
		r.Branch, r.Head, r.Dirty, string(argv), r.Status, r.FailedPhase, r.ExitCode,
		r.Queue, r.Sync, r.Execution, r.Retrieval, r.Total,
		r.Upload.Files, r.Upload.Bytes, r.Download.Files, r.Download.Bytes, string(artifacts))
	if err != nil {
		return err
	}
	id := r.ID
	if id == 0 {
		id, err = result.LastInsertId()
		if err != nil {
			return err
		}
	}
	// Even an unknown origin has a record. Only older writers omitted it.
	if _, err := tx.Exec(`INSERT OR REPLACE INTO build_sessions VALUES(?,?,?)`, id, r.Session, r.CacheHit); err != nil {
		return err
	}
	if pid == nil {
		writeJSON := func(enabled bool, query string, value any, extra ...any) error {
			if !enabled {
				return nil
			}
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			args := append([]any{id}, extra...)
			_, err = tx.Exec(query, append(args, string(data))...)
			return err
		}
		if err := writeJSON(r.Shared != nil, `INSERT OR REPLACE INTO shared_results VALUES(?,?)`, r.Shared); err != nil {
			return err
		}
		if err := writeJSON(len(r.Admissions) > 0, `INSERT OR REPLACE INTO build_admissions VALUES(?,?)`, r.Admissions); err != nil {
			return err
		}
		if err := writeJSON(r.Usage != nil, `INSERT OR REPLACE INTO build_usage VALUES(?,?,?)`, r.Usage, r.RepositoryID); err != nil {
			return err
		}
		if err := writeJSON(r.Profile, `INSERT OR REPLACE INTO build_profiles VALUES(?,?)`, r.Spans); err != nil {
			return err
		}
		if err := writeJSON(r.Hint.Tools != "" || r.Affinity != nil, `INSERT OR REPLACE INTO build_affinity VALUES(?,?,?,?,?)`,
			r.Affinity, r.Hint.Tools, r.Hint.Generation, r.ColdWorkspace); err != nil {
			return err
		}
		if onFinish != nil {
			if err := onFinish(tx, id); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.ID = id
	return nil
}

type Filter struct {
	Since   time.Time
	Project string
	Builder string
	Argv    []string
	Limit   int
}

// Filter predicates match builds columns; local_routes shares only started_ns and project.
func (f Filter) where() (string, []any, error) {
	query := " WHERE 1=1"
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
	if len(f.Argv) > 0 {
		argv, err := json.Marshal(f.Argv)
		if err != nil {
			return "", nil, err
		}
		query += " AND argv=?"
		args = append(args, string(argv))
	}
	return query, args, nil
}

func (s *Store) List(filter Filter) ([]build.Run, error) {
	predicate, args, err := filter.where()
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+columns+` FROM builds`+predicate+
		` ORDER BY id DESC LIMIT ?`, append(args, filter.Limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var runs []build.Run
	for rows.Next() {
		r, err := scanBuild(rows, false)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

func (s *Store) Get(id int64) (build.Run, error) {
	r, err := scanBuild(s.db.QueryRow(`SELECT `+columns+` FROM builds WHERE id = ?`, id), false)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("build %d not found", id)
	}
	if err == nil {
		err = s.db.QueryRow(`SELECT session, cache_hit FROM build_sessions WHERE build_id=?`, id).Scan(&r.Session, &r.CacheHit)
		if errors.Is(err, sql.ErrNoRows) {
			r.Session = "legacy"
			err = nil
		} else if err == nil && r.Session == "" {
			r.Session = "unknown"
		}
	}
	if err == nil {
		r.Profile, err = s.optionalJSON(id, `SELECT spans FROM build_profiles WHERE build_id=?`, &r.Spans)
	}
	if err == nil {
		_, err = s.optionalJSON(id, `SELECT result FROM shared_results WHERE build_id=?`, &r.Shared)
	}
	if err == nil {
		_, err = s.optionalJSON(id, `SELECT attempts FROM build_admissions WHERE build_id=?`, &r.Admissions)
	}
	if err == nil {
		_, err = s.optionalJSON(id, `SELECT usage FROM build_usage WHERE build_id=?`, &r.Usage)
	}
	if err == nil {
		// A failed lease can leave no SSH candidate at all. The pressure
		// row distinguishes these failures from worker rejections.
		var provider, stage string
		err = s.db.QueryRow(`SELECT provider,CASE
			WHEN reason='warm' OR provision_ns>0 THEN 'provider handoff'
			WHEN start_ns IS NOT NULL THEN 'provider start'
			ELSE 'provider preflight' END
			FROM pressure WHERE build_id=? AND outcome='failed'`, id).Scan(&provider, &stage)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		} else if err == nil && !slices.ContainsFunc(r.Admissions, func(a build.Admission) bool {
			return a.Builder == "ephemeral:"+provider
		}) {
			r.Admissions = append(r.Admissions, build.Admission{Builder: "ephemeral:" + provider, Status: "no offer", Failure: stage})
		}
	}
	if err == nil {
		var decision []byte
		err = s.db.QueryRow(`SELECT tools,generation,cold,decision FROM build_affinity WHERE build_id=?`, id).Scan(&r.Hint.Tools, &r.Hint.Generation, &r.ColdWorkspace, &decision)
		if errors.Is(err, sql.ErrNoRows) {
			return r, nil
		}
		if err == nil {
			err = json.Unmarshal(decision, &r.Affinity)
		}
	}
	return r, err
}

func (s *Store) optionalJSON(id int64, query string, into any) (bool, error) {
	var data []byte
	err := s.db.QueryRow(query, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, into)
}

func scanDurations(ctx context.Context, db *sql.DB, query string, args ...any) ([]time.Duration, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var samples []time.Duration
	for rows.Next() {
		var d time.Duration
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		samples = append(samples, d)
	}
	return samples, rows.Err()
}

func scanBuild(row interface{ Scan(...any) error }, exporting bool) (build.Run, error) {
	var r build.Run
	var started int64
	var pid *int
	var argv, artifacts []byte
	fields := []any{&r.ID, &started, &pid, &r.Project, &r.Root, &r.Dir, &r.Workspace, &r.Builder, &r.Platform,
		&r.Branch, &r.Head, &r.Dirty, &argv, &r.Status, &r.FailedPhase, &r.ExitCode,
		&r.Queue, &r.Sync, &r.Execution, &r.Retrieval, &r.Total,
		&r.Upload.Files, &r.Upload.Bytes, &r.Download.Files, &r.Download.Bytes, &artifacts}
	var cold *bool
	var shared []byte
	if exporting {
		fields = append(fields, &r.ExportTask, &r.CacheHit, &cold, &r.ExportProvision, &shared)
	}
	if err := row.Scan(fields...); err != nil {
		return r, err
	}
	if cold != nil {
		r.TrackWorkspace, r.ColdWorkspace = true, *cold
	}
	// Optional history must not block delivery or expose partially decoded data.
	if len(shared) > 0 && json.Unmarshal(shared, &r.Shared) != nil {
		r.Shared = nil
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
