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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

var (
	errLocked      = &Error{Status: http.StatusLocked, Message: "this storage is locked: open it with its key first"}
	errUnloaded    = &Error{Status: http.StatusServiceUnavailable, Code: "try_again", Message: "this storage was closed while the request ran, so try again"}
	errTooManyOpen = &Error{Status: http.StatusConflict, Message: fmt.Sprintf("%d storages are open already, lock one first", maxOpenStorages)}
	errWrongKey    = &Error{Status: http.StatusForbidden, Message: "this key does not fit this storage"}
	errNoStorage   = &Error{Status: http.StatusNotFound, Message: "no storage with this key was found in your Lichess account"}
	errNotFound    = &Error{Status: http.StatusNotFound, Message: "not found"}
	errBadKey      = &Error{Status: http.StatusBadRequest, Message: "that is not a storage key: a key starts with cdbkey_"}
)

const keyPrefix = "cdbkey_"

// storage is one that is in memory, because it is open in the dashboard, or
// because a program uses it. Its key is only here.
type storage struct {
	account, id string
	key         []byte
	warning     string
	state       atomic.Pointer[state]

	mu    sync.Mutex
	cache map[string][]byte // files by ID, all of them read back from Lichess once

	// Guarded by Store.mu.
	unlocked bool      // open in the dashboard
	used     time.Time // when the dashboard last asked for its data
	called   time.Time // when a program last did
	users    int       // requests that work with it now
}

func (st *storage) name() string { return st.account + "/" + st.id }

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

// loaded returns a storage that is in memory. The request has checked that its
// sender may use it.
func (s *Store) loaded(account, id string) (*storage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.open[account+"/"+id]; st != nil {
		return st, nil
	}
	return nil, errUnloaded
}

// still makes sure that a storage was not deleted or replaced while waiting.
func (s *Store) still(st *storage) error {
	if now, err := s.loaded(st.account, st.id); err != nil || now != st {
		return errUnloaded
	}
	return nil
}

// opened reports whether a storage is open in the dashboard.
func (s *Store) opened(account, id string) (st *storage, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st = s.open[account+"/"+id]
	return st, st != nil && st.unlocked
}

// enter lets a request of the dashboard work with an open storage until it
// calls leave.
func (s *Store) enter(a account, id string) (leave func(), err error) {
	s.lockIdle(a)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.open[a.ID+"/"+id]
	if st == nil || !st.unlocked {
		return nil, errLocked
	}
	st.used = s.now()
	return s.pin(st), nil
}

// pin keeps a storage in memory. The caller holds s.mu, but not when it calls unpin.
func (s *Store) pin(st *storage) (unpin func()) {
	st.users++
	return func() {
		s.mu.Lock()
		st.users--
		s.mu.Unlock()
		s.sweep()
	}
}

// setOpen opens a storage in the dashboard. It refuses when the account has too
// many open.
func (s *Store) setOpen(st *storage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !st.unlocked && s.countOpen(st.account) >= maxOpenStorages {
		return errTooManyOpen
	}
	st.unlocked, st.used = true, s.now()
	s.open[st.name()] = st
	return nil
}

func (s *Store) countOpen(account string) (n int) {
	for _, st := range s.open {
		if st.account == account && st.unlocked {
			n++
		}
	}
	return n
}

func (s *Store) openCount(account string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.countOpen(account)
}

// lock closes storages in the dashboard, by ID or all of an account. Programs
// can go on.
func (s *Store) lock(account, id string) {
	s.mu.Lock()
	for _, st := range s.open {
		if st.account == account && (id == "" || st.id == id) {
			st.unlocked = false
		}
	}
	s.mu.Unlock()
	s.sweep()
}

// unload removes storages from memory at once, by the start of their names.
func (s *Store) unload(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.open {
		if strings.HasPrefix(name, prefix) {
			delete(s.open, name)
		}
	}
}

// sweep removes storages from memory that are locked and that no program used
// for a while. One that a request works with stays until that is done.
func (s *Store) sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var idle []*storage // the one unused for longest first
	programs := 0
	for _, st := range s.open {
		if st.unlocked {
			continue
		}
		programs++
		if st.users == 0 {
			idle = append(idle, st)
		}
	}
	slices.SortFunc(idle, func(a, b *storage) int { return a.called.Compare(b.called) })
	for _, st := range idle {
		if programs > maxLoaded || s.now().Sub(st.called) >= loadedTime {
			delete(s.open, st.name())
			programs--
		}
	}
}

// lockIdle locks the storages in the dashboard that an account has not used for
// the time it chose.
func (s *Store) lockIdle(a account) {
	if a.AutoLock == 0 {
		return
	}
	oldest := s.now().Add(-time.Duration(a.AutoLock) * time.Minute)
	var idle []string
	s.mu.Lock()
	for _, st := range s.open {
		if st.account == a.ID && st.unlocked && !st.used.After(oldest) {
			idle = append(idle, st.id)
		}
	}
	s.mu.Unlock()
	for _, id := range idle {
		s.lock(a.ID, id)
		s.note(context.Background(), a.ID, id, "Storage locked after %d minutes without use", a.AutoLock)
	}
}

// lockAllIdle does it for everyone, so that keys do not stay in memory for
// longer when nobody asks.
func (s *Store) lockAllIdle(ctx context.Context) {
	accounts := map[string]bool{}
	s.mu.Lock()
	for _, st := range s.open {
		accounts[st.account] = true
	}
	s.mu.Unlock()
	for id := range accounts {
		if a, err := s.account(ctx, id); err == nil {
			s.lockIdle(a)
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
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), count(CASE WHEN name = $1 THEN 1 END) > 0 FROM storages WHERE account = $2`, name, a.ID).Scan(&count, &taken); err != nil {
		return "", "", err
	}
	if taken {
		return "", "", &Error{Status: http.StatusConflict, Message: "you already have a storage with this name"}
	}
	if count >= s.limits.Storages {
		return "", "", &Error{Status: http.StatusConflict, Message: fmt.Sprintf("an account can have %d storages", s.limits.Storages)}
	}
	if s.openCount(a.ID) >= maxOpenStorages {
		return "", "", errTooManyOpen
	}
	st := &storage{account: a.ID, key: make([]byte, codec.KeySize), cache: map[string][]byte{}}
	for used := true; used; {
		rand.Read(st.key)
		st.id = fingerprint(st.key)
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM blocks WHERE account = $1 AND storage = $2)`, a.ID, st.id).Scan(&used); err != nil {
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
	if st, err := s.loaded(a.ID, id); err == nil { // open already, or used by a program
		if string(st.key) != string(raw) {
			return nil, errWrongKey
		}
		return st, s.setOpen(st)
	}
	if s.openCount(a.ID) >= maxOpenStorages {
		return nil, errTooManyOpen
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
	err = s.db.QueryRowContext(ctx, `SELECT name FROM storages WHERE account = $1 AND id = $2`, a.ID, id).Scan(&real)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, err
	}
	if name != real {
		return 0, &Error{Status: http.StatusBadRequest, Message: "the name does not match, so nothing was deleted"}
	}
	jobs, err := s.jobs(ctx, `storage = $1 AND account = $2`, id, a.ID)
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
		if _, err := tx.Exec(`UPDATE blocks SET state = $1 WHERE account = $2 AND storage = $3`, stateGarbage, a.ID, id); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT coalesce(sum(games), 0) FROM blocks WHERE account = $1 AND storage = $2`, a.ID, id).Scan(&games); err != nil {
			return err
		}
		for _, table := range []string{"jobs", "api_use"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE account = $1 AND storage = $2`, a.ID, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM storages WHERE account = $1 AND id = $2`, a.ID, id)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.unload(a.ID + "/" + id)
	s.note(ctx, a.ID, id, "Storage deleted, %d games to remove from Lichess", games)
	s.wake()
	return games, nil
}
