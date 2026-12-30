package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

const (
	// MaxLichessBytes keeps a compressed value inside one study. Lichess allows 64
	// chapters, and a new study already holds an empty one.
	MaxLichessBytes  = 4 << 10
	maxLichessGames  = 60
	lichessClientID  = "chess-db-self-hosted"
	lichessStudyName = "Chess-DB data"
	rateLimitPause   = time.Minute
)

// Error is safe to show to API clients.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

var (
	errNotConnected = &Error{http.StatusConflict, "no Lichess account is connected"}
	errRateLimited  = &Error{http.StatusServiceUnavailable, "Lichess rate limit reached, wait a minute and try again"}
	errRefused      = &Error{http.StatusBadGateway, "Lichess refused the request, disconnect and reconnect your account"}
	errGone         = &Error{http.StatusBadGateway, "Lichess could not find the study"}
	errUnreachable  = &Error{http.StatusBadGateway, "could not reach Lichess"}
)

type account struct {
	User  string `json:"user"`
	Token string `json:"token"`
}

type pendingLogin struct {
	verifier, redirectURI string
	expires               time.Time
}

// lichess talks to the Lichess API. mu is held for a whole operation, which
// also satisfies the API rule of one request at a time.
type lichess struct {
	base string
	dir  string
	http *http.Client

	mu           sync.Mutex
	blockedUntil time.Time
	viewed       string // study and chapters whose games are in viewedPGN, for the replay viewer
	viewedPGN    string

	loginMu sync.Mutex
	logins  map[string]pendingLogin
}

func newLichess(base, dir string) (*lichess, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("Lichess URL %q must use https, or http on localhost", base)
	}
	return &lichess{
		base:   strings.TrimRight(base, "/"),
		dir:    dir,
		logins: map[string]pendingLogin{},
		http: &http.Client{
			Timeout: 90 * time.Second,
			// Never carry the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// call sends one request. The caller holds mu.
func (l *lichess) call(ctx context.Context, token, method, path string, form url.Values) ([]byte, error) {
	if time.Now().Before(l.blockedUntil) {
		return nil, errRateLimited
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Chess-DB (self-hosted)")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := l.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	switch {
	case res.StatusCode/100 == 2:
		return body, nil
	case res.StatusCode == http.StatusTooManyRequests:
		l.blockedUntil = time.Now().Add(rateLimitPause)
		return nil, errRateLimited
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		return nil, errRefused
	case res.StatusCode == http.StatusNotFound:
		return nil, errGone
	}
	return nil, &Error{http.StatusBadGateway, fmt.Sprintf("Lichess returned status %d", res.StatusCode)}
}

// ---- Account ----

func (l *lichess) tokenPath() string { return filepath.Join(l.dir, "lichess.token") }

// adoptLogin keeps a login saved when each project had its own, as
// lichess-N.token. Further ones wait until the current login is disconnected.
func (l *lichess) adoptLogin() error {
	if _, err := os.Stat(l.tokenPath()); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old, err := filepath.Glob(filepath.Join(l.dir, "lichess-*.token"))
	if err != nil || len(old) == 0 {
		return err
	}
	return os.Rename(old[0], l.tokenPath())
}

func (l *lichess) account() (account, error) {
	var a account
	sealed, err := os.ReadFile(l.tokenPath())
	if errors.Is(err, os.ErrNotExist) {
		return a, errNotConnected
	}
	if err != nil {
		return a, err
	}
	data, err := unprotect(sealed)
	if err != nil {
		return a, fmt.Errorf("unlock Lichess token: %w", err)
	}
	return a, json.Unmarshal(data, &a)
}

func (l *lichess) saveAccount(a account) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	sealed, err := protect(data)
	if err != nil {
		return err
	}
	path := l.tokenPath()
	if err := os.WriteFile(path+".new", sealed, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func randomString() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// startLogin begins the OAuth PKCE flow and returns the page to send the user to.
func (l *lichess) startLogin(redirectURI string) (state, link string) {
	state, verifier := randomString(), randomString()
	challenge := sha256.Sum256([]byte(verifier))
	l.loginMu.Lock()
	defer l.loginMu.Unlock()
	clear(l.logins) // only the latest login can finish
	l.logins[state] = pendingLogin{verifier, redirectURI, time.Now().Add(10 * time.Minute)}
	return state, l.base + "/oauth?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {lichessClientID},
		"redirect_uri":          {redirectURI},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"scope":                 {"study:read study:write"},
		"state":                 {state},
	}.Encode()
}

func (l *lichess) takeLogin(state string) (pendingLogin, bool) {
	l.loginMu.Lock()
	defer l.loginMu.Unlock()
	p, ok := l.logins[state]
	delete(l.logins, state)
	return p, ok && time.Now().Before(p.expires)
}

func (l *lichess) finishLogin(ctx context.Context, p pendingLogin, code string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	body, err := l.call(ctx, "", "POST", "/api/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {p.verifier},
		"redirect_uri":  {p.redirectURI},
		"client_id":     {lichessClientID},
	})
	if err != nil {
		return err
	}
	var grant struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &grant); err != nil || grant.AccessToken == "" {
		return errors.New("Lichess returned no access token")
	}
	body, err = l.call(ctx, grant.AccessToken, "GET", "/api/account", nil)
	if err != nil {
		return err
	}
	var user struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(body, &user); err != nil || user.Username == "" {
		return errors.New("Lichess returned no username")
	}
	return l.saveAccount(account{user.Username, grant.AccessToken})
}

// disconnect revokes the token at Lichess, then forgets it.
func (l *lichess) disconnect(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, err := l.account()
	if err != nil {
		return err
	}
	// A refusal means the token is already dead.
	if _, err := l.call(ctx, a.Token, "DELETE", "/api/token", nil); err != nil && !errors.Is(err, errRefused) {
		return err
	}
	return os.Remove(l.tokenPath())
}

// ---- Studies ----

func (l *lichess) createStudy(ctx context.Context, token string) (string, error) {
	body, err := l.call(ctx, token, "POST", "/api/study", url.Values{
		"name": {lichessStudyName}, "visibility": {"private"},
		"computer": {"nobody"}, "explorer": {"nobody"}, "cloneable": {"nobody"}, "chat": {"nobody"},
		"shareable": {"owner"}, // "nobody" would block our own export
	})
	if err != nil {
		return "", err
	}
	var study struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &study); err != nil || !lichessID.MatchString(study.ID) {
		return "", errors.New("Lichess returned no study ID")
	}
	return study.ID, nil
}

func (l *lichess) importGames(ctx context.Context, token, study string, games []string) ([]string, error) {
	body, err := l.call(ctx, token, "POST", "/api/study/"+study+"/import-pgn", url.Values{"pgn": {codec.Join(games)}})
	if err != nil {
		return nil, err
	}
	var result struct {
		Chapters []struct {
			ID string `json:"id"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("read import result: %w", err)
	}
	if len(result.Chapters) != len(games) {
		return nil, &Error{http.StatusBadGateway, fmt.Sprintf("Lichess imported %d of %d games, nothing was changed", len(result.Chapters), len(games))}
	}
	ids := make([]string, len(games))
	for i, c := range result.Chapters {
		ids[i] = c.ID
	}
	return ids, nil
}

var (
	lichessID  = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)
	chapterURL = regexp.MustCompile(`(?m)^\[ChapterURL "[^"]*/study/[A-Za-z0-9]{8}/([A-Za-z0-9]{8})"\]`)
	ourEvent   = regexp.MustCompile(`(?m)^\[Event "Chess-DB"\]`)
)

// export returns the PGN of every chapter in a study by chapter ID.
func (l *lichess) export(ctx context.Context, token, study string) (map[string]string, error) {
	body, err := l.call(ctx, token, "GET", "/api/study/"+study+".pgn?clocks=false&comments=false&variations=false", nil)
	if err != nil {
		return nil, err
	}
	chapters := map[string]string{}
	for i, text := range strings.Split(strings.ReplaceAll(string(body), "\r", ""), "\n\n[") {
		if i > 0 {
			text = "[" + text
		}
		if m := chapterURL.FindStringSubmatch(text); m != nil {
			chapters[m[1]] = strings.TrimSpace(text)
		}
	}
	return chapters, nil
}

func (l *lichess) readGames(ctx context.Context, token, study string, ids []string) (string, error) {
	chapters, err := l.export(ctx, token, study)
	if err != nil {
		return "", err
	}
	games := make([]string, len(ids))
	for i, id := range ids {
		if games[i] = chapters[id]; games[i] == "" {
			return "", fmt.Errorf("study %s has no chapter %s", study, id)
		}
	}
	l.viewed, l.viewedPGN = study+strings.Join(ids, ","), codec.Join(games)
	return l.viewedPGN, nil
}

// clear deletes the chapters this app created in a study and nothing else.
// Lichess has no API to delete the study itself.
func (l *lichess) clear(ctx context.Context, token, study string, ids []string) error {
	chapters, err := l.export(ctx, token, study)
	if err != nil {
		return err
	}
	for id, text := range chapters {
		if !slices.Contains(ids, id) && !ourEvent.MatchString(text) {
			continue
		}
		if _, err := l.call(ctx, token, "DELETE", "/api/study/"+study+"/"+id, nil); err != nil && !errors.Is(err, errGone) {
			return err
		}
	}
	return nil
}

// store uploads games and returns their chapter IDs once they read back intact.
func (l *lichess) store(ctx context.Context, token, study string, games []string, value []byte) ([]string, error) {
	ids, err := l.importGames(ctx, token, study, games)
	if err != nil {
		return nil, err
	}
	stored, err := l.readGames(ctx, token, study, ids)
	if err != nil {
		return nil, err
	}
	back, err := codec.Decode(stored)
	if err != nil {
		return nil, fmt.Errorf("verify Lichess copy: %w", err)
	}
	if !bytes.Equal(back, value) {
		return nil, errors.New("verify Lichess copy: bytes differ")
	}
	return ids, nil
}
