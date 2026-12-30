package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/SayanNnd/Chess-DB/codec"
)

var (
	errLocked    = &Error{Status: http.StatusLocked, Message: "this storage is locked: open it with its key in the dashboard first"}
	errWrongKey  = &Error{Status: http.StatusForbidden, Message: "this key does not fit this storage"}
	errNoStorage = &Error{Status: http.StatusNotFound, Message: "no storage with this key was found in your Lichess account"}
	errNotFound  = &Error{Status: http.StatusNotFound, Message: "not found"}
	errBadKey    = &Error{Status: http.StatusBadRequest, Message: "that is not a storage key: a key starts with cdbkey_"}
)

const keyPrefix = "cdbkey_"

// storage is an open one. Its key is only here, in memory.
type storage struct {
	account, id string
	key         []byte
	warning     string
	state       atomic.Pointer[state]

	mu    sync.Mutex
	cache map[string][]byte // files by ID, all of them read back from Lichess once
}

// fingerprint names a storage by its key without giving anything away about it.
func fingerprint(key []byte) string {
	sum := sha256.Sum256(append([]byte("chess-db storage\x00"), key...))
	return hex.EncodeToString(sum[:4])
}

func parseKey(text string) ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(text), keyPrefix))
	if err != nil || len(key) != codec.KeySize {
		return nil, errBadKey
	}
	return key, nil
}

func validStorageName(name string) bool {
	return strings.TrimSpace(name) == name && name != "" && validText(name, 64)
}

func (s *Store) opened(account, id string) (*storage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.open[account+"/"+id]; st != nil {
		return st, nil
	}
	return nil, errLocked
}

// setOpen refuses when the account has too many storages open.
func (s *Store) setOpen(st *storage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for name := range s.open {
		if strings.HasPrefix(name, st.account+"/") && name != st.account+"/"+st.id {
			n++
		}
	}
	if n >= maxOpenStorages {
		return &Error{Status: http.StatusConflict, Message: fmt.Sprintf("%d storages are open already, lock one first", n)}
	}
	s.open[st.account+"/"+st.id] = st
	return nil
}

func (s *Store) openCount(account string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.open {
		if strings.HasPrefix(name, account+"/") {
			n++
		}
	}
	return n
}

func (s *Store) lock(account, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, account+"/"+id)
}

func (s *Store) lockAll(account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.open {
		if strings.HasPrefix(name, account+"/") {
			delete(s.open, name)
		}
	}
}

// createStorage makes a storage, opens it and returns its key, which is not kept.
func (s *Store) createStorage(ctx context.Context, a account, name string) (id, key string, err error) {
	if err := a.mayWrite(); err != nil {
		return "", "", err
	}
	if !validStorageName(name) {
		return "", "", &Error{Status: http.StatusBadRequest, Message: "a name has 1 to 64 bytes, without spaces around it"}
	}
	// One at a time, so that two requests cannot both take the last place.
	release, err := s.hold(ctx, a.ID+"/new")
	if err != nil {
		return "", "", err
	}
	defer release()
	var count int
	var taken bool
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(name = ?), 0) FROM storages WHERE account = ?`, name, a.ID).Scan(&count, &taken); err != nil {
		return "", "", err
	}
	if taken {
		return "", "", &Error{Status: http.StatusConflict, Message: "you already have a storage with this name"}
	}
	if count >= s.limits.Storages {
		return "", "", &Error{Status: http.StatusConflict, Message: fmt.Sprintf("an account can have %d storages", s.limits.Storages)}
	}
	if s.openCount(a.ID) >= maxOpenStorages {
		return "", "", &Error{Status: http.StatusConflict, Message: fmt.Sprintf("%d storages are open already, lock one first", maxOpenStorages)}
	}
	st := &storage{account: a.ID, key: make([]byte, codec.KeySize), cache: map[string][]byte{}}
	for used := true; used; {
		rand.Read(st.key)
		st.id = fingerprint(st.key)
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM blocks WHERE account = ? AND storage = ?)`, a.ID, st.id).Scan(&used); err != nil {
			return "", "", err
		}
	}
	st.state.Store(&state{files: map[string]file{}})
	c, err := s.commit(ctx, a, st, kindCreate, createBody(name), nil)
	if err != nil {
		return "", "", err
	}
	if err := s.setOpen(st); err != nil {
		return "", "", err
	}
	s.note(ctx, a.ID, st.id, "Storage created, %d games", c.Games)
	return st.id, keyPrefix + base64.RawURLEncoding.EncodeToString(st.key), nil
}

// openStorage finds the storage of a key and reads it from Lichess. A wanted
// ID makes sure that the key is for the storage the user picked.
func (s *Store) openStorage(ctx context.Context, a account, key, want string) (*storage, error) {
	raw, err := parseKey(key)
	if err != nil {
		return nil, err
	}
	id := fingerprint(raw)
	if want != "" && want != id {
		return nil, errWrongKey
	}
	if err := s.mayRead(a); err != nil {
		return nil, err
	}
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return nil, err
	}
	defer release()
	if st, err := s.opened(a.ID, id); err == nil {
		if string(st.key) != string(raw) {
			return nil, errWrongKey
		}
		return st, nil
	}
	if s.openCount(a.ID) >= maxOpenStorages {
		return nil, &Error{Status: http.StatusConflict, Message: fmt.Sprintf("%d storages are open already, lock one first", maxOpenStorages)}
	}
	loaded, warning, err := s.load(ctx, a, id, raw)
	if err != nil {
		return nil, err
	}
	st := &storage{account: a.ID, id: id, key: raw, warning: warning, cache: map[string][]byte{}}
	st.state.Store(loaded)
	if err := s.setOpen(st); err != nil {
		return nil, err
	}
	s.note(ctx, a.ID, id, "Storage opened, %d commits read", len(loaded.history))
	s.wake()
	return st, nil
}

// deleteStorage forgets a storage at once. The worker then deletes its games.
// It needs no key, so that a storage whose key is lost can go too.
func (s *Store) deleteStorage(ctx context.Context, a account, id, name string) (games int, err error) {
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return 0, err
	}
	defer release()
	var real string
	err = s.db.QueryRowContext(ctx, `SELECT name FROM storages WHERE account = ? AND id = ?`, a.ID, id).Scan(&real)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, err
	}
	if name != real {
		return 0, &Error{Status: http.StatusBadRequest, Message: "the name does not match, so nothing was deleted"}
	}
	jobs, err := s.jobs(ctx, `storage = ? AND account = ?`, id, a.ID)
	if err != nil {
		return 0, err
	}
	// After this no worker step for one of these jobs is running.
	held, err := s.hold(ctx, a.ID)
	if err != nil {
		return 0, err
	}
	defer held()
	for _, j := range jobs {
		if err := s.staging.remove(ctx, j.id); err != nil {
			return 0, err
		}
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE blocks SET state = ? WHERE account = ? AND storage = ?`, stateGarbage, a.ID, id); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT coalesce(sum(games), 0) FROM blocks WHERE account = ? AND storage = ?`, a.ID, id).Scan(&games); err != nil {
			return err
		}
		for _, table := range []string{"jobs", "api_use"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE account = ? AND storage = ?`, a.ID, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM storages WHERE account = ? AND id = ?`, a.ID, id)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.lock(a.ID, id)
	s.note(ctx, a.ID, id, "Storage deleted, %d games to remove from Lichess", games)
	s.wake()
	return games, nil
}

// ---- API keys ----

// setAPIKey replaces the storage's API key and returns the new one, or removes it.
func (s *Store) setAPIKey(ctx context.Context, a account, id string, on bool) (key string, err error) {
	var sum []byte
	if on {
		if a.Suspended {
			return "", errBanned
		}
		key = "cdbapi_" + randomString()
		sum = hash(key)
	}
	r, err := s.db.ExecContext(ctx, `UPDATE storages SET api_hash = ? WHERE account = ? AND id = ?`, sum, a.ID, id)
	if err != nil {
		return "", err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return "", errors.Join(err, errNotFound)
	}
	s.note(ctx, a.ID, id, "API key %s", map[bool]string{true: "created", false: "revoked"}[on])
	return key, nil
}

// apiKey returns the account and storage that a key belongs to.
func (s *Store) apiKey(ctx context.Context, key string) (a account, id string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT account, id FROM storages WHERE api_hash = ?`, hash(key)).Scan(&a.ID, &id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !s.invited(a.ID) {
		return a, "", &Error{Status: http.StatusUnauthorized, Message: "unknown API key"}
	}
	if err != nil {
		return a, "", err
	}
	a, err = s.account(ctx, a.ID)
	return a, id, err
}
