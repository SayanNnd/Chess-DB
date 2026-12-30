package server

import (
	"database/sql"
	"fmt"
	"log"
	"path/filepath"
	"time"
)

// upgrade merges an index from when each project had its own token and keys
// into one set of keys. It saves a copy of that index first.
func upgrade(db *sql.DB, dir string) error {
	const hasProjects = `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'projects')`
	var old bool
	if err := db.QueryRow(hasProjects).Scan(&old); err != nil || !old {
		return err
	}
	backup := filepath.Join(dir, "index-before-upgrade-"+time.Now().Format("20060102-150405.000")+".db")
	if _, err := db.Exec(`VACUUM INTO ?`, backup); err != nil {
		return fmt.Errorf("save a copy first: %w", err)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Another process may have finished the upgrade meanwhile.
	if err := tx.QueryRow(hasProjects).Scan(&old); err != nil || !old {
		return err
	}
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.Exec(query, args...)
		}
	}
	// Indexes from before Lichess support lack the study column and table.
	var hasStudy bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('entries') WHERE name = 'study')`).Scan(&hasStudy); err != nil {
		return err
	}
	if !hasStudy {
		exec(`ALTER TABLE entries ADD COLUMN study TEXT NOT NULL DEFAULT ''`)
		exec(`CREATE TABLE IF NOT EXISTS studies (id TEXT PRIMARY KEY, project_id INTEGER, owner TEXT)`)
	}
	exec(`ALTER TABLE entries RENAME TO old_entries`)
	exec(`ALTER TABLE studies RENAME TO old_studies`)
	exec(schema)
	exec(`INSERT INTO studies (id, owner) SELECT id, owner FROM old_studies`)
	if err != nil {
		return err
	}

	type row struct {
		id           int64
		project, key string
	}
	var entries []row
	taken := map[string]bool{}
	rows, err := tx.Query(`SELECT e.rowid, p.name, e.key FROM old_entries e JOIN projects p ON p.id = e.project_id ORDER BY p.id, e.key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e row
		if err := rows.Scan(&e.id, &e.project, &e.key); err != nil {
			return err
		}
		entries = append(entries, e)
		taken[e.key] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	used := map[string]bool{}
	for _, e := range entries {
		key := e.key
		if used[key] {
			// The first project keeps the plain key; later ones get "project:key".
			base := e.project + ":" + e.key
			key = base[:min(len(base), 128)]
			for n := 2; taken[key]; n++ {
				key = fmt.Sprintf("%s-%d", base[:min(len(base), 120)], n)
			}
			taken[key] = true
			log.Printf("key %q of project %q is now %q", e.key, e.project, key)
		}
		used[key] = true
		exec(`INSERT INTO entries (key, content_type, size, digest, games, study)
			SELECT ?, content_type, size, digest, games, study FROM old_entries WHERE rowid = ?`, key, e.id)
	}
	var before, after int
	if err == nil {
		err = tx.QueryRow(`SELECT (SELECT count(*) FROM old_entries), (SELECT count(*) FROM entries)`).Scan(&before, &after)
	}
	if err == nil && before != after {
		err = fmt.Errorf("%d of %d keys copied", after, before)
	}
	exec(`DROP TABLE old_entries`)
	exec(`DROP TABLE old_studies`)
	exec(`DROP TABLE projects`)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("upgraded the index to work without tokens; the earlier one is saved as %s", backup)
	return nil
}
