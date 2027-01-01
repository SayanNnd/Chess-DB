package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var proxyHostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

func flagInt(on bool) int {
	if on {
		return 1
	}
	return 0
}

func connectIndex(dir, databaseURL string) (*sql.DB, error) {
	if databaseURL == "" {
		return openIndex(dir)
	}
	u, err := url.Parse(databaseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || strings.Trim(u.Path, "/") == "" {
		return nil, errors.New("DATABASE_URL must be a PostgreSQL connection URL")
	}
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("invalid DATABASE_URL")
	}
	// Reject plaintext or failover hosts for a remote database. Local integration
	// tests can use the disposable PostgreSQL server without TLS.
	if (!isLoopbackHost(cfg.Host) && cfg.TLSConfig == nil) || len(cfg.Fallbacks) > 0 {
		return nil, errors.New("DATABASE_URL needs a single host and sslmode=require or stronger for remote PostgreSQL")
	}
	if strings.HasSuffix(strings.SplitN(cfg.Host, ".", 2)[0], "-pooler") {
		return nil, errors.New("DATABASE_URL needs the direct Neon endpoint for the single-server lock")
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, errors.New("cannot connect to the PostgreSQL index, check DATABASE_URL and database availability")
	}
	return db, nil
}

const postgresIndexVersion = 1

// Hold a session lock on a dedicated connection. Render can otherwise run two
// copies during a deploy, while the Lichess worker relies on process-local locks.
func lockPostgresIndex(db *sql.DB) (*sql.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var locked bool
	err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(1070031830)`).Scan(&locked)
	if err != nil || !locked {
		conn.Close()
		return nil, errors.Join(err, errors.New("the PostgreSQL index needs one active Chess-DB process; stop the other server before starting this one"))
	}
	return conn, nil
}

// Both indexes use the same columns. PostgreSQL needs bytea and an explicit row
// sequence for the two tables whose dashboard ordering uses SQLite's rowid.
var postgresSchema = strings.NewReplacer(
	"BLOB", "BYTEA",
	"INTEGER", "BIGINT",
	"CREATE TABLE IF NOT EXISTS blocks (", "CREATE TABLE blocks (rowid BIGINT GENERATED ALWAYS AS IDENTITY,",
	"CREATE TABLE IF NOT EXISTS activity (", "CREATE TABLE activity (rowid BIGINT GENERATED ALWAYS AS IDENTITY,",
	"CREATE TABLE IF NOT EXISTS ", "CREATE TABLE ",
	"CREATE INDEX IF NOT EXISTS ", "CREATE INDEX ",
).Replace(indexSchema)

func upgradePostgres(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1070031829)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS chessdb_index_version (
		id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	err = tx.QueryRowContext(ctx, `SELECT version FROM chessdb_index_version WHERE id = 1`).Scan(&version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, postgresSchema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO chessdb_index_version VALUES (1, $1)`, postgresIndexVersion); err != nil {
			return err
		}
	case err != nil:
		return err
	case version != postgresIndexVersion:
		return fmt.Errorf("unsupported PostgreSQL index schema version %d", version)
	}
	return tx.Commit()
}

func checkPostgresVersion(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var version int
	if err := db.QueryRowContext(ctx, `SELECT version FROM chessdb_index_version WHERE id = 1`).Scan(&version); err != nil {
		return fmt.Errorf("start the hosted server once to initialize this PostgreSQL index: %w", err)
	}
	if version != postgresIndexVersion {
		return fmt.Errorf("unsupported PostgreSQL index schema version %d", version)
	}
	return nil
}
