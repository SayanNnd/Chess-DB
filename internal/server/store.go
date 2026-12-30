// Package server stores values as chess games on disk and serves them over HTTP.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	_ "modernc.org/sqlite"

	"github.com/SayanNnd/Chess-DB/codec"
)

var (
	ErrNotFound = errors.New("not found")
	projectName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

const schema = `
CREATE TABLE IF NOT EXISTS projects (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	token_hash BLOB UNIQUE -- NULL when revoked
);
CREATE TABLE IF NOT EXISTS entries (
	project_id INTEGER NOT NULL REFERENCES projects(id),
	key TEXT NOT NULL,
	content_type TEXT NOT NULL,
	size INTEGER NOT NULL,
	digest BLOB NOT NULL,
	games TEXT NOT NULL, -- JSON array of local PGN IDs, in decode order
	PRIMARY KEY (project_id, key)
);`

// Store keeps the index in SQLite and each game in its own PGN file. PGN files
// are never changed or deleted once indexed, so readers need no locking.
type Store struct {
	db  *sql.DB
	dir string
}

type Entry struct {
	Key         string `json:"key"`
	ContentType string `json:"contentType"`
	Size        int    `json:"size"`
	Games       int    `json:"games"`
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "games"), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "index.db")+
		"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open index: %w", err)
	}
	return &Store{db, dir}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// IssueToken creates the project if needed and gives it a new token, replacing any earlier one.
func (s *Store) IssueToken(project string) (string, error) {
	if !projectName.MatchString(project) {
		return "", errors.New("project name must match [A-Za-z0-9._-]{1,64}")
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	token := "cdb_" + base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.Exec(`INSERT INTO projects (name, token_hash) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET token_hash = excluded.token_hash`, project, hash[:])
	if err != nil {
		return "", err
	}
	return token, nil
}

// RevokeToken disables the project's token and keeps its data.
func (s *Store) RevokeToken(project string) error {
	res, err := s.db.Exec(`UPDATE projects SET token_hash = NULL WHERE name = ?`, project)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(fmt.Errorf("unknown project %q", project), err)
	}
	return nil
}

// Authenticate returns the project a token belongs to, or ErrNotFound.
func (s *Store) Authenticate(ctx context.Context, token string) (int64, error) {
	hash := sha256.Sum256([]byte(token))
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM projects WHERE token_hash = ?`, hash[:]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func (s *Store) gamePath(id string) string { return filepath.Join(s.dir, "games", id+".pgn") }

func writeSynced(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Sync(), f.Close())
}

func (s *Store) readGames(ids []string) (string, error) {
	games := make([]string, len(ids))
	for i, id := range ids {
		b, err := os.ReadFile(s.gamePath(id))
		if err != nil {
			return "", err
		}
		games[i] = string(b)
	}
	return codec.Join(games), nil
}

// Put writes and verifies a fresh set of games, then switches the index to it.
func (s *Store) Put(ctx context.Context, project int64, key, contentType string, value []byte) (created bool, err error) {
	games, err := codec.Encode(value)
	if err != nil {
		return false, err
	}
	ids := make([]string, len(games))
	committing := false
	defer func() {
		// A failed commit may still have reached disk, so keep the games then.
		if err != nil && !committing {
			for _, id := range ids {
				if id != "" {
					os.Remove(s.gamePath(id))
				}
			}
		}
	}()
	for i, g := range games {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		raw := make([]byte, 16)
		rand.Read(raw)
		ids[i] = hex.EncodeToString(raw)
		if err := writeSynced(s.gamePath(ids[i]), g+"\n"); err != nil {
			return false, err
		}
	}
	stored, err := s.readGames(ids)
	if err != nil {
		return false, err
	}
	if back, err := codec.Decode(stored); err != nil {
		return false, fmt.Errorf("verify stored games: %w", err)
	} else if !bytes.Equal(back, value) {
		return false, errors.New("verify stored games: bytes differ")
	}

	list, err := json.Marshal(ids)
	if err != nil {
		return false, err
	}
	digest := sha256.Sum256(value)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM entries WHERE project_id = ? AND key = ?)`, project, key).Scan(&exists); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO entries (project_id, key, content_type, size, digest, games)
		VALUES (?, ?, ?, ?, ?, ?)`, project, key, contentType, len(value), digest[:], string(list)); err != nil {
		return false, err
	}
	committing = true
	return !exists, tx.Commit()
}

func (s *Store) lookup(ctx context.Context, project int64, key string) (contentType string, digest []byte, ids []string, err error) {
	var list string
	err = s.db.QueryRowContext(ctx, `SELECT content_type, digest, games FROM entries WHERE project_id = ? AND key = ?`, project, key).
		Scan(&contentType, &digest, &list)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil, ErrNotFound
	}
	if err != nil {
		return "", nil, nil, err
	}
	return contentType, digest, ids, json.Unmarshal([]byte(list), &ids)
}

// Get replays the stored games and returns the value only if its digest matches.
func (s *Store) Get(ctx context.Context, project int64, key string) (value []byte, contentType string, err error) {
	contentType, digest, ids, err := s.lookup(ctx, project, key)
	if err != nil {
		return nil, "", err
	}
	pgn, err := s.readGames(ids)
	if err != nil {
		return nil, "", err
	}
	value, err = codec.Decode(pgn)
	if err != nil {
		return nil, "", err
	}
	if sum := sha256.Sum256(value); !bytes.Equal(sum[:], digest) {
		return nil, "", errors.New("digest mismatch")
	}
	return value, contentType, nil
}

// Game returns the nth game of a value, counting from 1, with its encoding trace.
func (s *Store) Game(ctx context.Context, project int64, key string, n int) (*codec.GameTrace, string, error) {
	_, _, ids, err := s.lookup(ctx, project, key)
	if err != nil {
		return nil, "", err
	}
	if n < 1 || n > len(ids) {
		return nil, "", ErrNotFound
	}
	pgn, err := s.readGames(ids)
	if err != nil {
		return nil, "", err
	}
	trace, err := codec.Trace(pgn, n)
	if err != nil {
		return nil, "", err
	}
	one, err := s.readGames(ids[n-1 : n])
	return trace, one, err
}

// Delete removes the index entry. The PGN files stay.
func (s *Store) Delete(ctx context.Context, project int64, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM entries WHERE project_id = ? AND key = ?`, project, key)
	return err
}

func (s *Store) List(ctx context.Context, project int64) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, content_type, size, json_array_length(games) FROM entries WHERE project_id = ? ORDER BY key`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Key, &e.ContentType, &e.Size, &e.Games); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

// Backup copies the index and games into a new directory usable as a data directory.
func (s *Store) Backup(dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	// Index first: every game it names is already on disk and is never removed.
	if _, err := s.db.Exec(`VACUUM INTO ?`, filepath.Join(dest, "index.db")); err != nil {
		return err
	}
	return os.CopyFS(filepath.Join(dest, "games"), os.DirFS(filepath.Join(s.dir, "games")))
}
