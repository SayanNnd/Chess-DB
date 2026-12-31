package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

const (
	lichessClientID = "chess-db-self-hosted"
	logStudies      = "Chess-DB log"
	fileStudies     = "Chess-DB files"
	rateLimitPause  = time.Minute
	studyChapters   = 64 // Lichess allows no more
)

// Error is safe to show to API clients.
type Error struct {
	Status  int
	Code    string // for programs, or empty for the usual one of the status
	Message string
	RetryAt time.Time // when a limit has room again, if known
}

func (e *Error) Error() string { return e.Message }

var (
	errNotConnected = &Error{Status: http.StatusConflict, Code: "lichess_not_connected", Message: "no Lichess account is connected. Connect it in the dashboard"}
	errRateLimited  = &Error{Status: http.StatusServiceUnavailable, Message: "Lichess asked us to slow down. Try again in a minute"}
	errPaused       = &Error{Status: http.StatusServiceUnavailable, Code: "paused", Message: "the operator has paused all traffic to Lichess"}
	errRefused      = &Error{Status: http.StatusBadGateway, Message: "Lichess refused the request, disconnect and reconnect your account"}
	errGone         = &Error{Status: http.StatusBadGateway, Message: "Lichess could not find the study"}
	errUnreachable  = &Error{Status: http.StatusBadGateway, Message: "could not reach Lichess"}
)

// lichess talks to the Lichess API. The API rules ask for one request at a
// time and a full minute of silence after a 429 reply. Both hold for all users
// of this server together.
type lichess struct {
	base         string
	http         *http.Client
	turn         chan struct{} // held during a request; Go serves waiters in order, so users take turns
	blockedUntil atomic.Int64  // Unix nanoseconds
	allowed      func() error  // the operator's pause switch
	now          func() time.Time
}

func newLichess(base string) (*lichess, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("Lichess URL %q must use https, or http on localhost", base)
	}
	return &lichess{
		base:    strings.TrimRight(base, "/"),
		turn:    make(chan struct{}, 1),
		allowed: func() error { return nil },
		now:     time.Now,
		http: &http.Client{
			Timeout: 90 * time.Second,
			// Never carry the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (l *lichess) call(ctx context.Context, token, method, path string, form url.Values) ([]byte, error) {
	select {
	case l.turn <- struct{}{}:
		defer func() { <-l.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if l.now().UnixNano() < l.blockedUntil.Load() {
		return nil, errRateLimited
	}
	if err := l.allowed(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Chess-DB (+https://github.com/SayanNnd/Chess-DB)")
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
		l.blockedUntil.Store(l.now().Add(rateLimitPause).UnixNano())
		return nil, errRateLimited
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		return nil, errRefused
	case res.StatusCode == http.StatusNotFound:
		return nil, errGone
	}
	return nil, &Error{Status: http.StatusBadGateway, Message: fmt.Sprintf("Lichess returned status %d", res.StatusCode)}
}

var (
	lichessID  = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)
	chapterURL = regexp.MustCompile(`(?m)^\[ChapterURL "[^"]*/study/[A-Za-z0-9]{8}/([A-Za-z0-9]{8})"\]`)
	ourEvent   = regexp.MustCompile(`(?m)^\[Event "Chess-DB ([0-9a-f]{24})"\]`)
)

func (l *lichess) createStudy(ctx context.Context, token, name string) (string, error) {
	body, err := l.call(ctx, token, "POST", "/api/study", url.Values{
		"name": {name}, "visibility": {"private"},
		"computer": {"nobody"}, "explorer": {"nobody"}, "cloneable": {"nobody"}, "chat": {"nobody"},
		"shareable": {"owner"}, // "nobody" would block our own export
	})
	if err != nil {
		return "", err
	}
	var study struct{ ID string }
	if err := json.Unmarshal(body, &study); err != nil || !lichessID.MatchString(study.ID) {
		return "", errors.New("Lichess returned no study ID")
	}
	return study.ID, nil
}

// findStudies returns the IDs of the account's studies with a name.
func (l *lichess) findStudies(ctx context.Context, a account, name string) ([]string, error) {
	body, err := l.call(ctx, a.Token, "GET", "/api/study/by/"+a.ID, nil)
	if err != nil {
		return nil, err
	}
	var ids []string
	for line := range strings.Lines(string(body)) {
		var study struct{ ID, Name string }
		if json.Unmarshal([]byte(line), &study) == nil && study.Name == name && lichessID.MatchString(study.ID) {
			ids = append(ids, study.ID)
		}
	}
	return ids, nil
}

func (l *lichess) importGames(ctx context.Context, token, study string, games []string) error {
	body, err := l.call(ctx, token, "POST", "/api/study/"+study+"/import-pgn", url.Values{"pgn": {codec.Join(games)}})
	if err != nil {
		return err
	}
	var result struct{ Chapters []struct{ ID string } }
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("read import result: %w", err)
	}
	if len(result.Chapters) != len(games) {
		return &Error{Status: http.StatusBadGateway, Message: fmt.Sprintf("Lichess imported %d of %d games", len(result.Chapters), len(games))}
	}
	return nil
}

type chapter struct {
	id    string
	pgn   string
	block string // empty if this app did not make it
}

// export returns the chapters of a study in order.
func (l *lichess) export(ctx context.Context, token, study string) ([]chapter, error) {
	body, err := l.call(ctx, token, "GET", "/api/study/"+study+".pgn?clocks=false&comments=false&variations=false", nil)
	if err != nil {
		return nil, err
	}
	var chapters []chapter
	for i, text := range strings.Split(strings.ReplaceAll(string(body), "\r", ""), "\n\n[") {
		if i > 0 {
			text = "[" + text
		}
		if m := chapterURL.FindStringSubmatch(text); m != nil {
			c := chapter{id: m[1], pgn: strings.TrimSpace(text)}
			if e := ourEvent.FindStringSubmatch(text); e != nil {
				c.block = e[1]
			}
			chapters = append(chapters, c)
		}
	}
	return chapters, nil
}

// deleteChapter treats a chapter that is already gone as deleted.
func (l *lichess) deleteChapter(ctx context.Context, token, study, id string) error {
	_, err := l.call(ctx, token, "DELETE", "/api/study/"+study+"/"+id, nil)
	if errors.Is(err, errGone) {
		return nil
	}
	return err
}
