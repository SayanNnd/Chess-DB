package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"
)

// An API key works on its own: the index holds the storage key sealed with it,
// so a request brings all that is needed to read the storage from Lichess. The
// index has neither key in the clear.

const loadTime = 10 * time.Minute // at most, for one storage

var (
	errAPIKey = &Error{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "unknown API key"}
	errOldKey = &Error{Status: http.StatusConflict, Code: "api_key_outdated", Message: "this API key was made before keys worked on their own. Replace it in the dashboard, or use it once while the storage is open there"}
)

// apiSecret derives one of the two uses of an API key, which has 256 random bits.
func apiSecret(key, use string) []byte {
	b, err := hkdf.Key(sha256.New, []byte(key), nil, "chess-db api "+use, 32)
	if err != nil {
		panic(err) // the length is right
	}
	return b
}

func apiBox(key string) cipher.AEAD {
	block, _ := aes.NewCipher(apiSecret(key, "storage key")) // the length is right
	box, _ := cipher.NewGCMWithRandomNonce(block)
	return box
}

func wrap(st *storage, key string) []byte {
	return apiBox(key).Seal(nil, nil, st.key, []byte(st.name()))
}

// newAPIKey replaces the API key of an open storage and returns the new one,
// which is not kept.
func (s *Store) newAPIKey(ctx context.Context, a account, id string) (key string, err error) {
	if a.Suspended {
		return "", errBanned
	}
	st, err := s.loaded(a.ID, id)
	if err != nil {
		return "", err
	}
	key = "cdbapi_" + randomString()
	return key, s.saveAPIKey(ctx, a, id, "API key created", apiSecret(key, "lookup"), wrap(st, key))
}

// revokeAPIKey also removes the storage from memory if only programs used it.
func (s *Store) revokeAPIKey(ctx context.Context, a account, id string) error {
	if err := s.saveAPIKey(ctx, a, id, "API key revoked", nil, nil); err != nil {
		return err
	}
	s.forgetPrograms(a.ID, id)
	return nil
}

func (s *Store) saveAPIKey(ctx context.Context, a account, id, note string, lookup, box []byte) error {
	r, err := s.db.ExecContext(ctx, `UPDATE storages SET api_hash = $1, api_box = $2 WHERE account = $3 AND id = $4`, lookup, box, a.ID, id)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, errNotFound)
	}
	s.note(ctx, a.ID, id, "%s", note)
	return nil
}

func (s *Store) forgetPrograms(account, id string) {
	s.mu.Lock()
	if st := s.open[account+"/"+id]; st != nil {
		st.called = time.Time{}
	}
	s.mu.Unlock()
	s.sweep()
}

// apiKey returns the account and storage that a key belongs to, and the sealed
// storage key.
func (s *Store) apiKey(ctx context.Context, key string) (a account, id string, box []byte, err error) {
	// Keys from before api_box are found by their plain hash.
	err = s.db.QueryRowContext(ctx, `SELECT account, id, api_box FROM storages WHERE api_hash IN ($1, $2)`, apiSecret(key, "lookup"), hash(key)).Scan(&a.ID, &id, &box)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !s.invited(a.ID) {
		return a, "", nil, errAPIKey
	}
	if err != nil {
		return a, "", nil, err
	}
	a, err = s.account(ctx, a.ID)
	return a, id, box, err
}

// loading is a storage on its way into memory. Everyone who asks meanwhile
// waits for the same one.
type loading struct {
	done chan struct{}
	err  error
}

// enterAPI lets a program work with a storage until it calls leave, and reads
// the storage from Lichess first if it is not in memory. That does not open it
// in the dashboard.
func (s *Store) enterAPI(ctx context.Context, a account, id, key string, box []byte) (leave func(), err error) {
	name := a.ID + "/" + id
	if box == nil {
		if box, err = s.sealOldKey(ctx, a, id, key); err != nil {
			return nil, err
		}
	}
	timeout := time.NewTimer(s.loadWait)
	defer timeout.Stop()
	for {
		s.mu.Lock()
		if st := s.open[name]; st != nil {
			st.called = s.now()
			leave = s.pin(st)
			s.mu.Unlock()
			return leave, nil
		}
		l := s.loads[name]
		if l == nil {
			l = &loading{done: make(chan struct{})}
			s.loads[name] = l
			go func() {
				// Not bound to the request: when it gives up, the next one finds the result.
				ctx, cancel := context.WithTimeout(s.life, loadTime)
				defer cancel()
				l.err = s.loadAPI(ctx, a, id, key, box)
				s.mu.Lock()
				delete(s.loads, name)
				s.mu.Unlock()
				close(l.done)
			}()
		}
		s.mu.Unlock()
		select {
		case <-l.done:
			if l.err != nil {
				return nil, l.err
			}
		case <-timeout.C:
			return nil, &Error{Status: http.StatusServiceUnavailable, Code: "loading", RetryAt: time.Now().Add(5 * time.Second),
				Message: "the storage is still being read from Lichess, so try again in a few seconds"}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Store) loadAPI(ctx context.Context, a account, id, key string, box []byte) error {
	name := a.ID + "/" + id
	raw, err := apiBox(key).Open(nil, nil, box, []byte(name))
	if err != nil {
		log.Print("a sealed storage key does not fit its API key")
		return errAPIKey
	}
	if err := s.mayRead(a); err != nil {
		return err
	}
	release, err := s.hold(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	if _, err := s.loaded(a.ID, id); err == nil {
		return nil // opened in the dashboard meanwhile
	}
	loaded, warning, err := s.load(ctx, a, id, raw)
	if err != nil {
		return err
	}
	st := &storage{account: a.ID, id: id, key: raw, warning: warning, cache: map[string][]byte{}}
	st.state.Store(loaded)
	s.mu.Lock()
	st.called = s.now()
	s.open[name] = st
	s.mu.Unlock()
	// The key may have been revoked, or the account disconnected, while this ran.
	var now []byte
	err = s.db.QueryRowContext(ctx, `SELECT s.api_box FROM storages s JOIN accounts a ON a.id = s.account
		WHERE s.account = $1 AND s.id = $2 AND a.token IS NOT NULL`, a.ID, id).Scan(&now)
	if err != nil || !bytes.Equal(now, box) {
		s.forgetPrograms(a.ID, id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return errAPIKey
	}
	s.sweep()
	s.wake() // a big file may wait for the key
	return nil
}

// sealOldKey makes an API key from an earlier version work on its own, which
// takes the storage key from memory once.
func (s *Store) sealOldKey(ctx context.Context, a account, id, key string) ([]byte, error) {
	st, err := s.loaded(a.ID, id)
	if err != nil {
		return nil, errOldKey
	}
	box := wrap(st, key)
	_, err = s.db.ExecContext(ctx, `UPDATE storages SET api_box = $1 WHERE account = $2 AND id = $3 AND api_hash = $4 AND api_box IS NULL`, box, a.ID, id, hash(key))
	return box, err
}
