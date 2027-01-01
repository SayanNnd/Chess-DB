package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	loginTime          = 10 * time.Minute
	sessionTime        = 14 * 24 * time.Hour
	maxLogins          = 1000
	maxLoginsPerMinute = 10
	lichessScope       = "study:read study:write"
)

// account is a Lichess account. Its ID is the username in lower case.
type account struct {
	ID, Name  string
	Token     string // empty when disconnected
	Accepted  bool   // the fair-use notice
	Suspended bool
	Budget    int // games a day that a big file may use
	AutoLock  int // minutes without use until a storage locks itself, 0 for never
}

var (
	validAccount = regexp.MustCompile(`^[a-z0-9_-]{2,30}$`)

	errSignIn = &Error{Status: http.StatusUnauthorized, Message: "sign in first"}
	errNotice = &Error{Status: http.StatusForbidden, Code: "notice_not_accepted", Message: "accept the fair-use notice in the dashboard first"}
	errBanned = &Error{Status: http.StatusForbidden, Code: "suspended", Message: "this account is suspended: you can read and export your data, but not write"}
	errClosed = &Error{Status: http.StatusForbidden, Message: "this server is for invited accounts only"}
)

// sealer protects Lichess tokens at rest: with the server secret when hosted,
// with the Windows account otherwise.
type sealer struct{ box cipher.AEAD }

func newSealer(secret string) sealer {
	if secret == "" {
		return sealer{}
	}
	key := sha256.Sum256([]byte("chess-db tokens\x00" + secret))
	block, _ := aes.NewCipher(key[:]) // the key length is right
	box, _ := cipher.NewGCMWithRandomNonce(block)
	return sealer{box}
}

func (s sealer) seal(data []byte) ([]byte, error) {
	if s.box == nil {
		return protect(data)
	}
	return s.box.Seal(nil, nil, data, nil), nil
}

func (s sealer) open(data []byte) ([]byte, error) {
	if s.box == nil {
		return unprotect(data)
	}
	return s.box.Open(nil, nil, data, nil)
}

func (s *Store) account(ctx context.Context, id string) (account, error) {
	a := account{ID: id}
	var sealed []byte
	err := s.db.QueryRowContext(ctx, `SELECT name, token, accepted IS NOT NULL, suspended, coalesce(budget, $1), auto_lock FROM accounts WHERE id = $2`,
		s.limits.UserGames, id).Scan(&a.Name, &sealed, &a.Accepted, &a.Suspended, &a.Budget, &a.AutoLock)
	if errors.Is(err, sql.ErrNoRows) {
		return a, errSignIn
	}
	if err != nil {
		return a, err
	}
	a.Budget = min(a.Budget, s.limits.UserGames)
	if sealed != nil {
		s.mu.Lock()
		known := s.tokens[id]
		s.mu.Unlock()
		if known.sealed != string(sealed) {
			token, err := s.sealer.open(sealed)
			if err != nil {
				// Another Windows account or server secret. Signing in again fixes it.
				log.Printf("unlock a Lichess token: %v", err)
				return a, nil
			}
			known = unsealed{string(sealed), string(token)}
			s.mu.Lock()
			s.tokens[id] = known
			s.mu.Unlock()
		}
		a.Token = known.token
	}
	return a, nil
}

// unsealed remembers a token, because Windows takes long to unlock one.
type unsealed struct{ sealed, token string }

// localAccount returns the connected account in local mode, which has no sign-in.
func (s *Store) localAccount(ctx context.Context) (account, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE token IS NOT NULL LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return account{}, errNotConnected
	}
	if err != nil {
		return account{}, err
	}
	a, err := s.account(ctx, id)
	if err == nil && a.Token == "" {
		err = errNotConnected
	}
	return a, err
}

// mayWrite refuses writes that need the user or the operator to do something first.
func (a account) mayWrite() error {
	switch {
	case a.Suspended:
		return errBanned
	case a.Token == "":
		return errNotConnected
	case !a.Accepted:
		return errNotice
	}
	return nil
}

func randomString() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(secret string) []byte { h := sha256.Sum256([]byte(secret)); return h[:] }

// ---- Signing in with Lichess ----

type pendingLogin struct {
	verifier, redirectURI string
	expires               time.Time
}

// startLogin begins the OAuth PKCE flow and returns the page to send the user to.
func (s *Store) startLogin(redirectURI string) (state, link string, err error) {
	state, verifier := randomString(), randomString()
	challenge := sha256.Sum256([]byte(verifier))
	s.mu.Lock()
	defer s.mu.Unlock()
	for old, p := range s.logins {
		if s.now().After(p.expires) {
			delete(s.logins, old)
		}
	}
	if len(s.logins) >= maxLogins {
		return "", "", &Error{Status: http.StatusTooManyRequests, Message: "too many sign-ins at once, try again in a few minutes"}
	}
	s.logins[state] = pendingLogin{verifier, redirectURI, s.now().Add(loginTime)}
	return state, s.lichess.base + "/oauth?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {lichessClientID},
		"redirect_uri":          {redirectURI},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"scope":                 {lichessScope},
		"state":                 {state},
	}.Encode(), nil
}

func (s *Store) takeLogin(state string) (pendingLogin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.logins[state]
	delete(s.logins, state)
	return p, ok && s.now().Before(p.expires)
}

func (s *Store) finishLogin(ctx context.Context, p pendingLogin, code string) (string, error) {
	body, err := s.lichess.call(ctx, "", "POST", "/api/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {p.verifier},
		"redirect_uri":  {p.redirectURI},
		"client_id":     {lichessClientID},
	})
	if err != nil {
		return "", err
	}
	var grant struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &grant); err != nil || grant.AccessToken == "" {
		return "", errors.New("Lichess returned no access token")
	}
	id, err := s.saveLogin(ctx, grant.AccessToken)
	if err != nil {
		s.revoke(context.WithoutCancel(ctx), grant.AccessToken)
	}
	return id, err
}

func (s *Store) revoke(ctx context.Context, token string) error {
	// A refusal means the token is already dead.
	_, err := s.lichess.call(ctx, token, "DELETE", "/api/token", nil)
	if errors.Is(err, errRefused) {
		return nil
	}
	return err
}

func (s *Store) saveLogin(ctx context.Context, token string) (string, error) {
	body, err := s.lichess.call(ctx, token, "GET", "/api/account", nil)
	if err != nil {
		return "", err
	}
	var user struct{ Username string }
	if err := json.Unmarshal(body, &user); err != nil || !validAccount.MatchString(strings.ToLower(user.Username)) {
		return "", errors.New("Lichess returned no username")
	}
	id := strings.ToLower(user.Username)
	if !s.invited(id) {
		return "", errClosed
	}
	old, err := s.account(ctx, id)
	if err != nil && !errors.Is(err, errSignIn) {
		return "", err
	}
	sealed, err := s.sealer.seal([]byte(token))
	if err != nil {
		return "", err
	}
	if !s.hosted() {
		// Only one account is connected at a time.
		if current, err := s.localAccount(ctx); err == nil && current.ID != id {
			if err := s.disconnect(ctx, current); err != nil {
				return "", err
			}
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO accounts (id, name, token, created, connected) VALUES ($1, $2, $3, $4, $4)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, token = excluded.token, connected = excluded.connected`, id, user.Username, sealed, s.now().Unix())
	if err != nil {
		return "", err
	}
	if old.Token != "" {
		if err := s.revoke(ctx, old.Token); err != nil {
			log.Printf("revoke the previous token: %v", err)
		}
	}
	s.wake()
	return id, nil
}

// disconnect removes the account's storages from memory, revokes the token and forgets it.
func (s *Store) disconnect(ctx context.Context, a account) error {
	s.unload(a.ID + "/")
	if a.Token != "" {
		if err := s.revoke(ctx, a.Token); err != nil {
			return err
		}
	}
	s.mu.Lock()
	delete(s.tokens, a.ID)
	s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET token = NULL WHERE id = $1`, a.ID)
	return err
}

// deleteAccount removes everything this server holds about an account. What
// remains is what limits and suspensions need, so that leaving and coming back
// does not reset them.
func (s *Store) deleteAccount(ctx context.Context, a account) error {
	release, err := s.hold(ctx, a.ID) // so that no write or worker step is halfway
	if err != nil {
		return err
	}
	defer release()
	if err := s.disconnect(ctx, a); err != nil {
		return err
	}
	jobs, err := s.jobs(ctx, `account = $1`, a.ID)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err := s.staging.remove(ctx, j.id); err != nil {
			return err
		}
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"sessions", "storages", "studies", "blocks", "jobs", "activity", "api_use"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE account = $1`, a.ID); err != nil {
				return fmt.Errorf("delete from %s: %w", table, err)
			}
		}
		if a.Suspended {
			_, err := tx.Exec(`UPDATE accounts SET name = id, token = NULL, accepted = NULL, budget = NULL, auto_lock = 0 WHERE id = $1`, a.ID)
			return err
		}
		_, err := tx.Exec(`DELETE FROM accounts WHERE id = $1`, a.ID)
		return err
	})
}

// ---- Sessions, in hosted mode ----

func (s *Store) startSession(ctx context.Context, account string) (string, error) {
	secret := randomString()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires < $1`, s.now().Unix()); err != nil {
		return "", err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (hash, account, expires, created) VALUES ($1, $2, $3, $4)`,
		hash(secret), account, s.now().Add(sessionTime).Unix(), s.now().Unix())
	return secret, err
}

func (s *Store) session(ctx context.Context, secret string) (account, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT account FROM sessions WHERE hash = $1 AND expires > $2`, hash(secret), s.now().Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return account{}, errSignIn
	}
	if err != nil {
		return account{}, err
	}
	if !s.invited(id) {
		return account{}, errClosed
	}
	return s.account(ctx, id)
}

func (s *Store) endSession(ctx context.Context, secret string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = $1`, hash(secret))
	return err
}

// invited reports whether the operator lets an account use a hosted server.
func (s *Store) invited(id string) bool { return !s.hosted() || len(s.allow) == 0 || s.allow[id] }
