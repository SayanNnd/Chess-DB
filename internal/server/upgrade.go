package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// upgrade creates the tables. Values from before storages become old values,
// after a copy of that index is saved.
func (s *Store) upgrade() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > 2 {
		return fmt.Errorf("the index is from a newer Chess-DB")
	}
	var old bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'entries')`).Scan(&old); err != nil {
		return err
	}
	if version == 2 || !old {
		_, err := s.db.Exec(schema)
		return err
	}
	backup := filepath.Join(s.dir, "index-before-upgrade-"+time.Now().Format("20060102-150405.000")+".db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
		return fmt.Errorf("save a copy first: %w", err)
	}
	var token string
	err := s.tx(context.Background(), func(tx *sql.Tx) (err error) {
		has := func(table, column string) (yes bool) {
			if err == nil {
				err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, column).Scan(&yes)
			}
			return yes
		}
		exec := func(query string, args ...any) {
			if err == nil {
				_, err = tx.Exec(query, args...)
			}
		}
		projects, onLichess := has("entries", "project_id"), has("entries", "study")
		exec(`ALTER TABLE entries RENAME TO old_entries`)
		if onLichess {
			exec(`ALTER TABLE studies RENAME TO old_studies`)
		}
		exec(schema)
		if onLichess {
			// The first project keeps the plain key; later ones get "project:key".
			name, join := `e.key`, ``
			if projects {
				name = `CASE WHEN row_number() OVER (PARTITION BY e.key ORDER BY p.id) = 1 THEN e.key ELSE p.name || ':' || e.key END`
				join = `JOIN projects p ON p.id = e.project_id`
			}
			exec(`INSERT INTO old_values (key, content_type, size, digest, games, study, account)
				SELECT ` + name + `, e.content_type, e.size, e.digest, e.games, e.study, lower(coalesce(s.owner, ''))
				FROM old_entries e ` + join + ` LEFT JOIN old_studies s ON s.id = e.study WHERE e.study <> ''`)
		}
		if err == nil {
			err = reportLocal(tx, onLichess)
		}
		exec(`DROP TABLE old_entries`)
		if onLichess {
			exec(`DROP TABLE old_studies`)
		}
		if projects {
			exec(`DROP TABLE projects`)
		}
		if err == nil && !s.hosted() {
			token, err = s.adoptToken(tx)
		}
		return err
	})
	if err != nil {
		return err
	}
	if token != "" {
		// The token is in the index now.
		if err := os.Remove(token); err != nil {
			log.Printf("remove the old token file: %v", err)
		}
	}
	log.Printf("upgraded the index; the earlier one is saved as %s", backup)
	return nil
}

// reportLocal says where values are that were never on Lichess. Their files stay.
func reportLocal(tx *sql.Tx, onLichess bool) error {
	where := ``
	if onLichess {
		where = `WHERE study = ''`
	}
	rows, err := tx.Query(`SELECT key, games FROM old_entries ` + where)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, games string
		if err := rows.Scan(&key, &games); err != nil {
			return err
		}
		log.Printf("value %q was only on this computer. This version stores on Lichess only, so it is not listed any more. Its files stay in the games folder: %s. Joined into one file in this order, \"chessdb decode\" reads them", key, games)
	}
	return rows.Err()
}

// adoptToken moves a login from its own file into the index, and returns that file.
func (s *Store) adoptToken(tx *sql.Tx) (string, error) {
	files, err := filepath.Glob(filepath.Join(s.dir, "lichess*.token"))
	if err != nil || len(files) == 0 {
		return "", err
	}
	sealed, err := os.ReadFile(files[0])
	if err != nil {
		return "", err
	}
	data, err := unprotect(sealed)
	var a struct{ User, Token string }
	if err == nil {
		err = json.Unmarshal(data, &a)
	}
	if id := strings.ToLower(a.User); err == nil && validAccount.MatchString(id) && a.Token != "" {
		if sealed, err = s.sealer.seal([]byte(a.Token)); err != nil {
			return "", err
		}
		_, err = tx.Exec(`INSERT INTO accounts (id, name, token, created) VALUES (?, ?, ?, ?)`, id, a.User, sealed, s.now().Unix())
		return files[0], err
	}
	log.Printf("the saved Lichess login cannot be read, connect again")
	return "", nil
}
