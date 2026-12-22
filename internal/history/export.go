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

// Recheck the policy in the statement that queues or selects the batch.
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

// QueueProjectExport is best effort: history and command exit status take precedence.
func (s *Store) QueueProjectExport(repo, name string, id int64) bool {
	if repo == "" || id <= 0 {
		return false
	}
	c, err := s.ExportConfig(repo)
	if err != nil || (!c.Inherited && c.Alias == "") || (c.Inherited && name == "") {
		return false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()
	if c.Inherited && c.Alias == "" {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO export_names VALUES(?,?)`, repo, name); err != nil {
			return false
		}
		c.Alias = name
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO export_queue SELECT ?5,?1 WHERE `+samePolicy, repo, c.Alias, c.Builders, c.Inherited, id)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false
	}
	if task := exportTask(c.Alias); task != "" {
		if _, err = tx.Exec(`INSERT INTO export_tasks VALUES(?,?)`, id, task); err != nil {
			return false
		}
	}
	if _, err = tx.Exec(`DELETE FROM export_queue WHERE build_id IN
		(SELECT build_id FROM export_queue WHERE repository=? ORDER BY build_id DESC LIMIT -1 OFFSET 128)`, repo); err != nil {
		return false
	}
	return tx.Commit() == nil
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
