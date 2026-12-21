package history

import (
	"database/sql"
	"errors"

	"github.com/ch55secake/nova/internal/build"
)

// Export preferences are local to the client, never read from a checkout.
type ExportConfig struct {
	Alias    string
	Builders bool
	Pending  int
}

func (s *Store) ExportConfig(repo string) (ExportConfig, error) {
	var c ExportConfig
	err := s.db.QueryRow(`SELECT alias,builders,(SELECT count(*) FROM export_queue WHERE repository=?)
		FROM export_projects WHERE repository=?`, repo, repo).Scan(&c.Alias, &c.Builders, &c.Pending)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	return c, err
}

func (s *Store) SetExport(repo, alias string, builders bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Never reassign queued work to a new alias or broader policy.
	if _, err = tx.Exec(`DELETE FROM export_queue WHERE repository=? AND NOT EXISTS
		(SELECT 1 FROM export_projects WHERE repository=? AND alias=? AND builders=?)`, repo, repo, alias, builders); err != nil {
		return err
	}
	if alias == "" {
		_, err = tx.Exec(`DELETE FROM export_projects WHERE repository=?`, repo)
	} else {
		_, err = tx.Exec(`INSERT OR REPLACE INTO export_projects VALUES(?,?,?)`, repo, alias, builders)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// QueueExport is best effort: history and command exit status take precedence.
func (s *Store) QueueExport(repo string, id int64) bool {
	if repo == "" || id <= 0 {
		return false
	}
	c, err := s.ExportConfig(repo)
	if err != nil || c.Alias == "" {
		return false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT OR IGNORE INTO export_queue SELECT ?,repository FROM export_projects
		WHERE repository=? AND alias=? AND builders=?`, id, repo, c.Alias, c.Builders)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false
	}
	if _, err = tx.Exec(`DELETE FROM export_queue WHERE build_id IN
		(SELECT build_id FROM export_queue WHERE repository=? ORDER BY build_id DESC LIMIT -1 OFFSET 128)`, repo); err != nil {
		return false
	}
	return tx.Commit() == nil
}

// ExportBatch closes the cursor before sending. A failed upload leaves the
// batch queued; stable trace/span IDs make retries safe after a crash.
func (s *Store) ExportBatch(repo string, send func([]build.Run, ExportConfig) error) (int, error) {
	c, err := s.ExportConfig(repo)
	if err != nil || c.Pending == 0 {
		return 0, err
	}
	rows, err := s.db.Query(`SELECT `+columns+` FROM builds WHERE id IN
		(SELECT build_id FROM export_queue JOIN export_projects USING(repository)
		WHERE repository=? AND alias=? AND builders=? ORDER BY build_id LIMIT 32)`, repo, c.Alias, c.Builders)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var runs []build.Run
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return 0, err
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil || len(runs) == 0 {
		return 0, err
	}
	if err := send(runs, c); err != nil {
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
	return len(runs), tx.Commit()
}
