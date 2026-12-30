// Package server stores values as chess games on disk and serves them over HTTP.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/SayanNnd/Chess-DB/codec"
)

var (
	ErrNotFound = errors.New("not found")
)

const schema = `
CREATE TABLE IF NOT EXISTS entries (
	key TEXT PRIMARY KEY,
	content_type TEXT NOT NULL,
	size INTEGER NOT NULL,
	digest BLOB NOT NULL,
	games TEXT NOT NULL, -- JSON array of local PGN IDs or Lichess chapter IDs, in decode order
	study TEXT NOT NULL DEFAULT '', -- Lichess study ID, or empty for local PGN files
	stored INTEGER -- bytes after compression, or NULL for values from before it
);
-- Every study this app created. One that no entry uses is free for the next write.
CREATE TABLE IF NOT EXISTS studies (
	id TEXT PRIMARY KEY,
	owner TEXT NOT NULL
);`

// Store keeps the index in SQLite and the games in local PGN files or Lichess
// studies. Local files are never changed or deleted once indexed, so readers
// need no locking.
type Store struct {
	db      *sql.DB
	dir     string
	lichess *lichess
}

type Entry struct {
	Key         string `json:"key"`
	ContentType string `json:"contentType"`
	Size        int    `json:"size"`
	Stored      int    `json:"stored"` // bytes after compression
	Games       int    `json:"games"`
	Store       string `json:"store"`
	URL         string `json:"url,omitempty"` // the Lichess study
}

// Open opens a data directory. lichessURL is normally https://lichess.org.
func Open(dir, lichessURL string) (*Store, error) {
	remote, err := newLichess(lichessURL, dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "games"), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "index.db")+
		"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if err := upgrade(db, dir); err != nil {
		db.Close()
		return nil, fmt.Errorf("upgrade index: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open index: %w", err)
	}
	// Indexes from before compression lack the stored column.
	var current bool
	err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('entries') WHERE name = 'stored')`).Scan(&current)
	if err == nil && !current {
		_, err = db.Exec(`ALTER TABLE entries ADD COLUMN stored INTEGER`)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("upgrade index: %w", err)
	}
	if err := remote.adoptLogin(); err != nil {
		db.Close()
		return nil, fmt.Errorf("keep Lichess login: %w", err)
	}
	return &Store{db, dir, remote}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) gamePath(id string) string { return filepath.Join(s.dir, "games", id+".pgn") }

func writeSynced(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Sync(), f.Close())
}

func (s *Store) readLocal(ids []string) (string, error) {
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
func (s *Store) Put(ctx context.Context, key, contentType string, value []byte, toLichess bool) (created bool, err error) {
	packed := codec.Pack(value)
	limit, place := MaxStoredBytes, "this server"
	if toLichess {
		limit, place = MaxLichessBytes, "Lichess"
	}
	if packed.Size() > limit {
		return false, &Error{http.StatusRequestEntityTooLarge,
			fmt.Sprintf("this value takes %d bytes after compression, and %s holds at most %d per value", packed.Size(), place, limit)}
	}
	games, err := packed.Games()
	if err != nil {
		return false, err
	}
	e := entry{contentType: contentType, size: len(value), stored: packed.Size()}
	sum := sha256.Sum256(value)
	e.digest = sum[:]
	if toLichess {
		return s.putLichess(ctx, key, e, games, value)
	}
	return s.putLocal(ctx, key, e, games, value)
}

func (s *Store) putLocal(ctx context.Context, key string, e entry, games []string, value []byte) (created bool, err error) {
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
	stored, err := s.readLocal(ids)
	if err != nil {
		return false, err
	}
	if back, err := codec.Decode(stored); err != nil {
		return false, fmt.Errorf("verify stored games: %w", err)
	} else if !bytes.Equal(back, value) {
		return false, errors.New("verify stored games: bytes differ")
	}
	e.ids = ids
	committing = true
	old, err := s.commit(ctx, key, e)
	if err != nil {
		return false, err
	}
	if old != nil && old.study != "" {
		s.lichess.mu.Lock()
		defer s.lichess.mu.Unlock()
		s.clearReplaced(ctx, old)
	}
	return old == nil, nil
}

func (s *Store) putLichess(ctx context.Context, key string, e entry, games []string, value []byte) (created bool, err error) {
	if len(games) > maxLichessGames {
		return false, &Error{http.StatusRequestEntityTooLarge, fmt.Sprintf("this value needs %d games, and Lichess storage allows %d", len(games), maxLichessGames)}
	}
	s.lichess.mu.Lock()
	defer s.lichess.mu.Unlock()
	a, err := s.lichess.account()
	if err != nil {
		return false, err
	}
	if e.study, err = s.freeStudy(ctx, a); err != nil {
		return false, err
	}
	e.ids, err = s.lichess.store(ctx, a.Token, e.study, games, value)
	if err != nil {
		// Best effort: the next write clears whatever this misses.
		if cleanErr := s.lichess.clear(context.WithoutCancel(ctx), a.Token, e.study, nil); cleanErr != nil {
			log.Printf("clean up failed write: %v", cleanErr)
		}
		return false, err
	}
	old, err := s.commit(ctx, key, e)
	if err != nil {
		return false, err
	}
	if old != nil && old.study != "" {
		s.clearReplaced(ctx, old)
	}
	return old == nil, nil
}

// freeStudy returns an empty study of ours that no entry uses, creating one if needed.
func (s *Store) freeStudy(ctx context.Context, a account) (string, error) {
	for {
		var id string
		err := s.db.QueryRowContext(ctx, `SELECT id FROM studies WHERE owner = ?
			AND id NOT IN (SELECT study FROM entries) LIMIT 1`, a.User).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
		err = s.lichess.clear(ctx, a.Token, id, nil)
		if !errors.Is(err, errGone) {
			return id, err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM studies WHERE id = ?`, id); err != nil {
			return "", err
		}
	}
	id, err := s.lichess.createStudy(ctx, a.Token)
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO studies (id, owner) VALUES (?, ?)`, id, a.User)
	return id, err
}

// clearReplaced removes a value that the index no longer names. Failure is not
// an error for the caller: freeStudy clears the study before reusing it.
func (s *Store) clearReplaced(ctx context.Context, old *entry) {
	a, err := s.studyAccount(ctx, old.study)
	if err == nil {
		err = s.lichess.clear(ctx, a.Token, old.study, old.ids)
	}
	if err != nil {
		log.Printf("clear replaced value: %v", err)
	}
}

// studyAccount returns the connected account if it owns the study.
func (s *Store) studyAccount(ctx context.Context, study string) (account, error) {
	a, err := s.lichess.account()
	if err != nil {
		return a, err
	}
	var owner string
	if err := s.db.QueryRowContext(ctx, `SELECT owner FROM studies WHERE id = ?`, study).Scan(&owner); err != nil {
		return a, err
	}
	if owner != a.User {
		return a, &Error{http.StatusConflict, "this value is stored on the Lichess account " + owner + ", connect that account"}
	}
	return a, nil
}

type entry struct {
	contentType string
	size        int
	stored      int
	digest      []byte
	ids         []string
	study       string
}

// commit points the key at e and returns the entry it replaced, if any.
func (s *Store) commit(ctx context.Context, key string, e entry) (old *entry, err error) {
	list, err := json.Marshal(e.ids)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	previous, err := lookup(ctx, tx, key)
	if err == nil {
		old = &previous
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO entries (key, content_type, size, digest, games, study, stored)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, key, e.contentType, e.size, e.digest, string(list), e.study, e.stored); err != nil {
		return nil, err
	}
	return old, tx.Commit()
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func lookup(ctx context.Context, db queryer, key string) (e entry, err error) {
	var list string
	err = db.QueryRowContext(ctx, `SELECT content_type, size, digest, games, study FROM entries WHERE key = ?`, key).
		Scan(&e.contentType, &e.size, &e.digest, &list, &e.study)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, err
	}
	return e, json.Unmarshal([]byte(list), &e.ids)
}

// games finds a key and reads its games from wherever they are stored.
func (s *Store) games(ctx context.Context, key string, allowViewed bool) (entry, string, error) {
	e, err := lookup(ctx, s.db, key)
	if err != nil {
		return e, "", err
	}
	if e.study != "" {
		s.lichess.mu.Lock()
		defer s.lichess.mu.Unlock()
		// A write may have replaced the study while this waited.
		if e, err = lookup(ctx, s.db, key); err != nil {
			return e, "", err
		}
	}
	if e.study == "" {
		pgn, err := s.readLocal(e.ids)
		return e, pgn, err
	}
	a, err := s.studyAccount(ctx, e.study)
	if err != nil {
		return e, "", err
	}
	if allowViewed && s.lichess.viewed == e.study+strings.Join(e.ids, ",") {
		return e, s.lichess.viewedPGN, nil
	}
	pgn, err := s.lichess.readGames(ctx, a.Token, e.study, e.ids)
	return e, pgn, err
}

// Get replays the stored games and returns the value only if its digest matches.
func (s *Store) Get(ctx context.Context, key string) (value []byte, contentType string, err error) {
	e, pgn, err := s.games(ctx, key, false)
	if err != nil {
		return nil, "", err
	}
	value, err = codec.Decode(pgn)
	if err != nil {
		return nil, "", err
	}
	if sum := sha256.Sum256(value); !bytes.Equal(sum[:], e.digest) {
		return nil, "", errors.New("digest mismatch")
	}
	return value, e.contentType, nil
}

// Game returns the nth game of a value, counting from 1, with its encoding trace.
// The viewer asks for games right after Get, so it may reuse that download.
func (s *Store) Game(ctx context.Context, key string, n int) (*codec.GameTrace, error) {
	e, pgn, err := s.games(ctx, key, true)
	if err != nil {
		return nil, err
	}
	if n < 1 || n > len(e.ids) {
		return nil, ErrNotFound
	}
	return codec.Trace(pgn, n)
}

// Delete removes the index entry. Local PGN files stay; Lichess chapters are
// deleted first, so a failure leaves the entry to try again.
func (s *Store) Delete(ctx context.Context, key string) error {
	e, err := lookup(ctx, s.db, key)
	if err == nil && e.study != "" {
		s.lichess.mu.Lock()
		defer s.lichess.mu.Unlock()
		e, err = lookup(ctx, s.db, key)
	}
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.study != "" {
		a, err := s.studyAccount(ctx, e.study)
		if err != nil {
			return err
		}
		if err := s.lichess.clear(ctx, a.Token, e.study, e.ids); err != nil && !errors.Is(err, errGone) {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM entries WHERE key = ?`, key)
	return err
}

func (s *Store) List(ctx context.Context) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, content_type, size, coalesce(stored, size), json_array_length(games), study FROM entries ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Entry{}
	for rows.Next() {
		var e Entry
		var study string
		if err := rows.Scan(&e.Key, &e.ContentType, &e.Size, &e.Stored, &e.Games, &study); err != nil {
			return nil, err
		}
		e.Store = "local"
		if study != "" {
			e.Store, e.URL = "lichess", s.lichess.base+"/study/"+study
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

// Backup copies the index and games into a new directory usable as a data directory.
// Lichess tokens are left out, and values on Lichess are only referenced.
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
