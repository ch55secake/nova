package history

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/ch55secake/nova/internal/build"
)

// Repository IDs are hex digests. This row supplies the machine-wide default.
const GlobalExport = "*"

// Export preferences are local to the client, never read from a checkout.
type ExportConfig struct {
	Alias     string
	Builders  bool
	Pending   int
	Inherited bool
}

// An explicit row (including an empty alias for an exclusion) wins over '*'.
const exportPolicy = `SELECT
	CASE WHEN repository=?1 THEN alias ELSE
		coalesce((SELECT alias FROM export_names WHERE repository=?1),'') END AS alias,
	builders, repository<>?1 AS inherited
	FROM export_projects WHERE repository IN (?1,'*')
	ORDER BY repository=?1 DESC LIMIT 1`

// Recheck the policy in the statement that selects the batch.
const samePolicy = `EXISTS (SELECT 1 FROM (` + exportPolicy + `)
	WHERE alias=?2 AND builders=?3 AND inherited=?4)`

func (s *Store) ExportConfig(repo string) (ExportConfig, error) {
	var c ExportConfig
	err := s.db.QueryRow(`SELECT alias,builders,inherited,
		(SELECT count(*) FROM export_queue WHERE repository=?1)
		FROM (`+exportPolicy+`)`, repo).Scan(&c.Alias, &c.Builders, &c.Inherited, &c.Pending)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	return c, err
}

func (s *Store) SetExport(repo, alias string, builders bool) error {
	return s.setExport(repo, alias, builders, false)
}

func (s *Store) InheritExport(repo string) error {
	return s.setExport(repo, "", false, true)
}

func (s *Store) setExport(repo, alias string, builders, inherit bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Never reassign queued work to a new alias or broader policy.
	scope := `repository=?1`
	if repo == GlobalExport {
		scope = `repository NOT IN (SELECT repository FROM export_projects)`
	}
	for _, table := range []string{"export_queue", "export_failures"} {
		if _, err = tx.Exec(`DELETE FROM `+table+` WHERE `+scope+` AND (?4 OR NOT EXISTS
			(SELECT 1 FROM export_projects WHERE repository=?1 AND alias=?2 AND builders=?3))`, repo, alias, builders, inherit); err != nil {
			return err
		}
	}
	if inherit || (repo == GlobalExport && alias == "") {
		_, err = tx.Exec(`DELETE FROM export_projects WHERE repository=?`, repo)
	} else {
		_, err = tx.Exec(`INSERT OR REPLACE INTO export_projects VALUES(?,?,?)`, repo, alias, builders)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

var openCodeID = regexp.MustCompile(`^ses_[A-Za-z0-9]{1,128}$`)

// Match Caelum's v1 identity before the detached worker loses the caller's
// environment. Never persist the session ID or infer it from a later flush.
func exportTask(alias string) string {
	id := os.Getenv("OPENCODE_SESSION_ID")
	if !openCodeID.MatchString(id) {
		return ""
	}
	key := sha256.Sum256([]byte(fmt.Sprintf(`["caelum", "%s", ["OpenCode", "%s"]]`, alias, id)))
	return hex.EncodeToString(key[16:])
}

// SaveAndQueue commits the final history and optional queue entry together.
// Never start the detached uploader until both are visible to other readers.
func (s *Store) SaveAndQueue(r *build.Run, name string) (bool, error) {
	var queued, attempted bool
	err := s.save(r, func(tx *sql.Tx, id int64) error {
		alias, ok := exportAlias(tx, r.RepositoryID, name)
		if !ok {
			return nil
		}
		attempted = true
		if _, err := tx.Exec("SAVEPOINT enqueue"); err != nil {
			return nil
		}
		queued = enqueue(tx, r.RepositoryID, alias, name, id)
		if !queued {
			_, err := tx.Exec("ROLLBACK TO enqueue")
			return err
		}
		// COMMIT releases the savepoint.
		return nil
	})
	if err != nil && attempted {
		// A SQLite error can abort the entire transaction, not just the
		// savepoint. Give history an independent chance without telemetry.
		return false, s.Save(r)
	}
	return queued, err
}

func (s *Store) QueueProjectExport(repo, name string, id int64) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()
	alias, ok := exportAlias(tx, repo, name)
	return ok && enqueue(tx, repo, alias, name, id) && tx.Commit() == nil
}

// Resolve policy in the same transaction as the insert. A concurrent policy
// change cannot slip between them. No pending count is needed here.
func exportAlias(tx *sql.Tx, repo, name string) (string, bool) {
	var c ExportConfig
	if repo == "" || tx.QueryRow(exportPolicy, repo).Scan(&c.Alias, &c.Builders, &c.Inherited) != nil {
		return "", false
	}
	if c.Inherited {
		return c.Alias, name != ""
	}
	return c.Alias, c.Alias != ""
}

func enqueue(tx *sql.Tx, repo, alias, name string, id int64) bool {
	if id <= 0 {
		return false
	}
	if alias == "" {
		if _, err := tx.Exec(`INSERT INTO export_names VALUES(?,?)`, repo, name); err != nil {
			return false
		}
		alias = name
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO export_queue VALUES(?,?)`, id, repo)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false
	}
	if task := exportTask(alias); task != "" {
		if _, err = tx.Exec(`INSERT INTO export_tasks VALUES(?,?)`, id, task); err != nil {
			return false
		}
	}
	if _, err = tx.Exec(`DELETE FROM export_queue WHERE build_id IN
		(SELECT build_id FROM export_queue WHERE repository=? ORDER BY build_id DESC LIMIT -1 OFFSET 128)`, repo); err != nil {
		return false
	}
	return true
}

// ExportWindow covers queued delivery attempts since the last acknowledgement.
type ExportWindow struct {
	SinceMS  int64
	Failures int64
}

// ExportBatch closes the cursor before sending. A failed upload leaves the
// batch queued; stable trace/span IDs make retries safe after a crash.
func (s *Store) ExportBatch(repo string, send func([]build.Run, ExportConfig, ExportWindow) error) (int, error) {
	c, err := s.ExportConfig(repo)
	if err != nil || c.Pending == 0 || c.Alias == "" {
		return 0, err
	}
	rows, err := s.db.Query(`SELECT `+columns+`,
		coalesce((SELECT task FROM export_tasks WHERE build_id=builds.id),''),
		(SELECT cache_hit FROM build_sessions WHERE build_id=builds.id AND cache_hit IN (0,1)),
		(SELECT cold FROM build_affinity WHERE build_id=builds.id AND cold IN (0,1)
			AND tools<>'' AND generation<>''),
		coalesce((SELECT provision_ns FROM pressure WHERE build_id=builds.id
			AND typeof(provision_ns)='integer'),0),
		(SELECT result FROM shared_results WHERE build_id=builds.id AND length(result)<=1024)
		FROM builds WHERE id IN
		(SELECT build_id FROM export_queue WHERE repository=?1 AND `+samePolicy+`
		ORDER BY build_id LIMIT 32)`, repo, c.Alias, c.Builders, c.Inherited)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var runs []build.Run
	for rows.Next() {
		r, err := scanBuild(rows, true)
		if err != nil {
			return 0, err
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil || len(runs) == 0 {
		return 0, err
	}
	// Diagnostics are best effort. Never hold a transaction across delivery,
	// or reintroduce failures after a policy change cleared the batch.
	var w ExportWindow
	err = s.db.QueryRow(`SELECT since_ms,attempts FROM export_failures WHERE repository=?`, repo).
		Scan(&w.SinceMS, &w.Failures)
	if errors.Is(err, sql.ErrNoRows) {
		w = ExportWindow{SinceMS: time.Now().UnixMilli()}
	} else if err != nil {
		// An unreadable counter is not evidence of zero failures.
		w = ExportWindow{}
	}
	if err := send(runs, c, w); err != nil {
		if w.SinceMS == 0 {
			return 0, err
		}
		_, _ = s.db.Exec(`INSERT INTO export_failures
			SELECT ?1,?5,1 WHERE `+samePolicy+` AND EXISTS
			(SELECT 1 FROM export_queue WHERE repository=?1 AND build_id=?6)
			ON CONFLICT(repository) DO UPDATE SET attempts=min(attempts+1,9007199254740991)`,
			repo, c.Alias, c.Builders, c.Inherited, w.SinceMS, runs[len(runs)-1].ID)
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range runs {
		if _, err = tx.Exec(`DELETE FROM export_queue WHERE repository=? AND build_id=?`, repo, r.ID); err != nil {
			return 0, err
		}
	}
	if w.Failures > 0 {
		_, _ = tx.Exec(`DELETE FROM export_failures WHERE repository=?`, repo)
	}
	return len(runs), tx.Commit()
}
