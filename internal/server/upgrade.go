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

// upgrade creates the tables, or brings those of an earlier version up to date.
// Values from before storages are not used any more: their rows stay in renamed
// tables, after a copy of that index is saved.
func (s *Store) upgrade() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > indexVersion {
		return fmt.Errorf("the index is from a newer Chess-DB")
	}
	if version == 2 {
		return s.tx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN auto_lock INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE accounts ADD COLUMN connected INTEGER;
				ALTER TABLE storages ADD COLUMN api_box BLOB;
				ALTER TABLE sessions ADD COLUMN created INTEGER;` + schema)
			return err
		})
	}
	var old, studies bool
	if err := s.db.QueryRow(`SELECT coalesce(max(name = 'entries'), 0), coalesce(max(name = 'studies'), 0) FROM sqlite_master WHERE type = 'table'`).Scan(&old, &studies); err != nil {
		return err
	}
	if version == indexVersion || !old {
		_, err := s.db.Exec(schema)
		return err
	}
	backup := filepath.Join(s.dir, "index-before-upgrade-"+time.Now().Format("20060102-150405.000")+".db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
		return fmt.Errorf("save a copy first: %w", err)
	}
	var token string
	err := s.tx(context.Background(), func(tx *sql.Tx) (err error) {
		rename := `ALTER TABLE entries RENAME TO old_entries;`
		if studies {
			rename += `ALTER TABLE studies RENAME TO old_studies;`
		}
		if _, err := tx.Exec(rename + schema); err != nil {
			return err
		}
		if !s.hosted() {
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
	log.Printf("upgraded the index; the earlier one is saved as %s. Values from before storages are not shown any more. Their rows, files and games were not changed", backup)
	return nil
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
