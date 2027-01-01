package server

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The archive uses the local SQLite schema, even when the source is PostgreSQL.
// Use named columns so older SQLite indexes with appended columns work too.
var archiveTables = []struct {
	name, columns, order string
}{
	{"accounts", "id,name,token,accepted,suspended,budget,created,auto_lock,connected", ""},
	{"storages", "account,id,name,created,seq,head,db_bytes,log_bytes,file_bytes,files,api_hash,api_box", ""},
	{"studies", "id,account,storage,kind,chapters", ""},
	{"blocks", "id,account,storage,study,kind,games,seq,state", " ORDER BY rowid"},
	{"usage", "account,at,games,studies,big", ""},
	{"api_use", "account,storage,day,requests", ""},
	{"activity", "account,storage,at,text", " ORDER BY rowid"},
	{"jobs", "id,account,storage,meta,size,parts,games,sent,checked,paused,problem,created", ""},
	{"settings", "key,value", ""},
}

func (s *Store) backupPostgres(dest string) (err error) {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	file := filepath.Join(dest, "index.db")
	defer func() {
		if err != nil {
			os.Remove(file)
			os.Remove(dest)
		}
	}()
	empty, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := empty.Close(); err != nil {
		return err
	}
	archive, err := sql.Open("sqlite", file)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, archive.Close()) }()
	ctx := context.Background()
	src, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer src.Rollback()
	dst, err := archive.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer dst.Rollback()
	if _, err := dst.ExecContext(ctx, schema); err != nil {
		return err
	}
	if err := copyIndex(ctx, src, dst); err != nil {
		return err
	}
	return dst.Commit()
}

// RestorePostgresIndex imports a sanitized SQLite backup into an empty index.
// Queued jobs still need their exact encrypted staging objects.
func RestorePostgresIndex(dir, databaseURL string, c S3Config) error {
	if databaseURL == "" {
		return errors.New("restore-index needs DATABASE_URL")
	}
	if _, err := os.Stat(filepath.Join(dir, "index.db")); err != nil {
		return err
	}
	source, err := OpenIndex(dir)
	if err != nil {
		return err
	}
	defer source.Close()
	ctx := context.Background()
	src, err := source.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer src.Rollback()
	remote, err := connectIndex("", databaseURL)
	if err != nil {
		return err
	}
	defer remote.Close()
	lock, err := lockPostgresIndex(remote)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := upgradePostgres(remote); err != nil {
		return err
	}
	dst, err := remote.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer dst.Rollback()
	tables := []string{"sessions"}
	for _, table := range archiveTables {
		tables = append(tables, table.name)
	}
	if _, err := dst.ExecContext(ctx, `LOCK TABLE `+strings.Join(tables, ", ")+` IN ACCESS EXCLUSIVE MODE NOWAIT`); err != nil {
		return fmt.Errorf("lock the destination index before restoring: %w", err)
	}
	for _, table := range tables {
		var used bool
		if err := dst.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+`)`).Scan(&used); err != nil {
			return err
		}
		if used {
			return fmt.Errorf("destination index is not empty (%s)", table)
		}
	}
	if err := checkArchiveStaging(ctx, src, c); err != nil {
		return err
	}
	if err := copyIndex(ctx, src, dst); err != nil {
		return err
	}
	return dst.Commit()
}

func checkArchiveStaging(ctx context.Context, src *sql.Tx, c S3Config) error {
	rows, err := src.QueryContext(ctx, `SELECT id FROM jobs`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bucket staging
	for rows.Next() {
		if c == (S3Config{}) {
			return errors.New("queued jobs need the original encrypted objects in the configured staging bucket")
		}
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if raw, err := hex.DecodeString(id); err != nil || len(raw) != 8 {
			return errors.New("invalid queued file ID in backup")
		}
		if bucket == nil {
			bucket, err = newStaging(c, "")
			if err != nil {
				return err
			}
		}
		if _, err := bucket.get(ctx, id, 0, 1); err != nil {
			return fmt.Errorf("queued file %s is unavailable in the staging bucket: %w", id, err)
		}
	}
	return rows.Err()
}

func copyIndex(ctx context.Context, src, dst *sql.Tx) error {
	for _, table := range archiveTables {
		columns := table.columns
		if table.name == "accounts" {
			columns = strings.Replace(columns, ",token,", ",NULL,", 1)
		}
		rows, err := src.QueryContext(ctx, `SELECT `+columns+` FROM `+table.name+table.order)
		if err != nil {
			return fmt.Errorf("read %s: %w", table.name, err)
		}
		err = copyIndexRows(ctx, dst, table.name, table.columns, rows)
		rows.Close()
		if err != nil {
			return fmt.Errorf("copy %s: %w", table.name, err)
		}
	}
	return nil
}

func copyIndexRows(ctx context.Context, dst *sql.Tx, table, columns string, rows *sql.Rows) error {
	n := strings.Count(columns, ",") + 1
	params := make([]string, n)
	values, fields := make([]any, n), make([]any, n)
	for i := range n {
		params[i] = fmt.Sprintf("$%d", i+1)
		fields[i] = &values[i]
	}
	insert := `INSERT INTO ` + table + ` (` + columns + `) VALUES (` + strings.Join(params, ",") + `)`
	for rows.Next() {
		if err := rows.Scan(fields...); err != nil {
			return err
		}
		if _, err := dst.ExecContext(ctx, insert, values...); err != nil {
			return err
		}
	}
	return rows.Err()
}
