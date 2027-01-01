package server

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

//go:embed web
var webFiles embed.FS

const (
	callbackPath = "/lichess/callback"
	maxJSON      = 1 << 20
	maxTry       = 400 // bytes, for 100 characters
	minAutoLock  = 5   // minutes
	maxAutoLock  = 7 * 24 * 60
)

type handler struct {
	*Store
	origin string // of the public URL, or empty when local
	host   string
	pages  string // version of the pages, as an ETag
}

type (
	// asUser handles a request of the dashboard.
	asUser func(w http.ResponseWriter, r *http.Request, a account) error
	// inStorage handles a request about one storage, of the dashboard or a program.
	inStorage func(w http.ResponseWriter, r *http.Request, a account, id string) error
)

// NewHandler serves the dashboard, its API under /v1/ and the API for programs
// under /api/v1/.
func NewHandler(s *Store) http.Handler {
	h := handler{Store: s}
	if s.hosted() {
		u, _ := url.Parse(s.publicURL) // checked at the start
		h.origin, h.host = u.Scheme+"://"+u.Host, u.Host
	}
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	h.pages = webVersion(web)
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, web, "docs.html") })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.pingIndex(r.Context()); err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /v1/me", h.me)
	mux.HandleFunc("POST /v1/try", h.try)
	mux.HandleFunc("POST /v1/login", h.login)
	mux.HandleFunc("GET "+callbackPath, h.callback)

	user := func(pattern string, next asUser) { mux.HandleFunc(pattern, h.user(next)) }
	user("POST /v1/logout", h.logout)
	user("POST /v1/accept", h.accept)
	user("PUT /v1/settings", h.settings)
	user("GET /v1/account", h.showAccount)
	user("DELETE /v1/account", h.removeAccount)
	user("DELETE /v1/sessions", h.signOutEverywhere)
	user("POST /v1/jobs/{job}/{action}", h.job)
	user("POST /v1/storages", h.create)
	user("POST /v1/open", h.openAny)

	in := func(pattern string, next inStorage) {
		method, path, _ := strings.Cut(pattern, " ")
		user(method+" /v1/storages/{storage}"+path, func(w http.ResponseWriter, r *http.Request, a account) error {
			return next(w, r, a, r.PathValue("storage"))
		})
	}
	in("POST /lock", h.lockOne)
	in("DELETE ", h.remove)
	in("GET ", h.overview)
	in("DELETE /apikey", h.dropAPIKey)

	// These need the storage to be open in the dashboard.
	open := func(pattern string, next inStorage) {
		in(pattern, func(w http.ResponseWriter, r *http.Request, a account, id string) error {
			leave, err := h.enter(a, id)
			if err != nil {
				return err
			}
			defer leave()
			return next(w, r, a, id)
		})
	}
	open("POST /apikey", h.makeAPIKey)
	open("GET /history", h.history)
	open("POST /restore", h.restoreCommit)
	open("GET /blocks", h.listBlocks)
	open("GET /blocks/{block}", h.showBlock)

	for pattern, next := range h.programRoutes() {
		open(pattern, next)
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" /api/v1"+path, h.program(next))
	}
	return h.guard(mux)
}

// programRoutes are the ones that programs reach too, with an API key.
// web/docs.html describes each of them, and a test checks that.
func (h handler) programRoutes() map[string]inStorage {
	return map[string]inStorage{
		"POST /sql":               h.sql,
		"GET /tables":             h.listTables,
		"GET /export":             h.export,
		"GET /files":              h.list,
		"PUT /files/{name...}":    h.put,
		"GET /files/{name...}":    h.get,
		"DELETE /files/{name...}": h.deleteOne,
	}
}

// webVersion lets browsers keep the pages until the program changes, because
// embedded files have no time of change.
func webVersion(web fs.FS) string {
	sum := sha256.New()
	fs.WalkDir(web, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(web, name)
		fmt.Fprintf(sum, "%s %d\n", name, len(data))
		sum.Write(data)
		return err
	})
	return `"` + hex.EncodeToString(sum.Sum(nil)[:8]) + `"`
}

// guard keeps other websites out.
func (h handler) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.URL.Path == "/healthz" { // the host may ask by another name
			next.ServeHTTP(w, r)
			return
		}
		if h.hosted() {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
			if r.Host != h.host && (h.proxyHost == "" || r.Host != h.proxyHost) {
				fail(w, &Error{Status: http.StatusForbidden, Message: "open this server by its public address"})
				return
			}
		} else if !isLoopbackHost(hostname(r.Host)) {
			// Any website can point its own name at 127.0.0.1 (DNS rebinding).
			fail(w, &Error{Status: http.StatusForbidden, Message: "open this server as localhost or 127.0.0.1"})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
			w.Header().Set("Cache-Control", "no-store")
			if !h.sameOrigin(r) {
				fail(w, &Error{Status: http.StatusForbidden, Message: "requests from other websites are not allowed"})
				return
			}
			// ServeMux would redirect names such as ".." instead of refusing them.
			if path.Clean(r.URL.Path) != r.URL.Path {
				fail(w, &Error{Status: http.StatusBadRequest, Message: "malformed path"})
				return
			}
		} else {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; media-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", h.pages)
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin refuses requests that a browser sends for another website, or for
// another app on a different localhost port. Other programs send neither header.
func (h handler) sameOrigin(r *http.Request) bool {
	origin := h.origin
	if origin == "" {
		origin = "http://" + r.Host
	}
	site, origins := r.Header.Get("Sec-Fetch-Site"), r.Header.Values("Origin")
	return (site == "" || site == "same-origin" || site == "none") &&
		(len(origins) == 0 || len(origins) == 1 && origins[0] == origin)
}

func hostname(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.Trim(hostport, "[]")
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// IsLoopback reports whether a listen address is reachable only from this machine.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && isLoopbackHost(host)
}

// ---- Answers ----

func reply(w http.ResponseWriter, status int, body any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
	return nil
}

func done(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// codes name the errors that have no name of their own, for programs.
var codes = map[int]string{
	http.StatusBadRequest:            "bad_request",
	http.StatusUnauthorized:          "not_signed_in",
	http.StatusForbidden:             "forbidden",
	http.StatusNotFound:              "not_found",
	http.StatusConflict:              "conflict",
	http.StatusRequestEntityTooLarge: "too_large",
	http.StatusLocked:                "locked",
	http.StatusTooManyRequests:       "too_many_requests",
	499:                              "cancelled",
	http.StatusInternalServerError:   "internal",
	http.StatusBadGateway:            "lichess_failed",
	http.StatusServiceUnavailable:    "lichess_busy",
	http.StatusGatewayTimeout:        "timeout",
}

func fail(w http.ResponseWriter, err error) {
	var e *Error
	switch {
	case errors.As(err, &e):
		if e.Status == http.StatusBadGateway {
			log.Printf("Lichess: %v", err)
		}
	case errors.Is(err, context.Canceled):
		e = &Error{Status: 499, Message: "the client went away"}
	case errors.Is(err, context.DeadlineExceeded):
		e = &Error{Status: http.StatusGatewayTimeout, Message: "this took too long"}
	default:
		log.Printf("error: %v", err)
		e = &Error{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	code := e.Code
	if code == "" {
		code = codes[e.Status]
	}
	body := map[string]any{"error": e.Message, "code": code}
	at := e.RetryAt
	if at.IsZero() && e.Status == http.StatusServiceUnavailable {
		at = time.Now().Add(rateLimitPause)
	}
	if !at.IsZero() {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(time.Until(at).Seconds())+1)))
		body["retryAt"] = at.UTC().Format(time.RFC3339)
	}
	reply(w, e.Status, body)
}

func (h handler) body(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return nil, &Error{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("this is larger than the limit of %d bytes. This is a small project on a free service, so please keep files small", limit)}
	}
	if err != nil {
		return nil, &Error{Status: http.StatusBadRequest, Message: "the upload was not complete"}
	}
	return data, nil
}

func (h handler) json(w http.ResponseWriter, r *http.Request, into any) error {
	data, err := h.body(w, r, maxJSON)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return &Error{Status: http.StatusBadRequest, Message: "malformed JSON: " + err.Error()}
	}
	return nil
}

// ---- Who is asking ----

func (h handler) cookie() string {
	if h.hosted() {
		return "__Host-session"
	}
	return "session"
}

func (h handler) current(r *http.Request) (account, error) {
	if !h.hosted() {
		return h.localAccount(r.Context())
	}
	c, err := r.Cookie(h.cookie())
	if err != nil {
		return account{}, errSignIn
	}
	return h.session(r.Context(), c.Value)
}

func (h handler) user(next asUser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, err := h.current(r)
		if err == nil {
			err = next(w, r, a)
		}
		if err != nil {
			fail(w, err)
		}
	}
}

func (h handler) program(next inStorage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, &Error{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "send an API key as Authorization: Bearer"})
			return
		}
		a, id, box, err := h.apiKey(r.Context(), key)
		if err == nil {
			err = h.countRequest(a.ID, id)
		}
		if err == nil {
			var leave func()
			if leave, err = h.enterAPI(r.Context(), a, id, key, box); err == nil {
				defer leave()
				err = next(w, r, a, id)
			}
		}
		if err != nil {
			fail(w, err)
		}
	}
}

// ---- Account ----

func (h handler) me(w http.ResponseWriter, r *http.Request) {
	a, err := h.current(r)
	paused, pauseErr := h.Paused()
	if pauseErr != nil {
		fail(w, pauseErr)
		return
	}
	base := map[string]any{"hosted": h.hosted(), "connected": false, "paused": paused}
	var e *Error
	if errors.As(err, &e) && (e == errSignIn || e == errNotConnected || e == errClosed) {
		reply(w, http.StatusOK, base)
		return
	}
	if err == nil {
		err = h.dashboard(r.Context(), a, base)
	}
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, base)
}

func (h handler) login(w http.ResponseWriter, r *http.Request) {
	base := h.origin
	if base == "" {
		base = "http://" + r.Host
	}
	state, link, err := h.startLogin(base + callbackPath)
	if err != nil {
		fail(w, err)
		return
	}
	// The cookie ties the login to this browser, so a forwarded link cannot
	// sign anyone in to someone else's account.
	http.SetCookie(w, &http.Cookie{Name: "lichess_state", Value: state, Path: callbackPath, MaxAge: int(loginTime.Seconds()),
		HttpOnly: true, Secure: h.hosted(), SameSite: http.SameSiteLaxMode})
	reply(w, http.StatusOK, map[string]string{"url": link})
}

func (h handler) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Del("ETag")
	http.SetCookie(w, &http.Cookie{Name: "lichess_state", Path: callbackPath, MaxAge: -1, HttpOnly: true, Secure: h.hosted(), SameSite: http.SameSiteLaxMode})
	say := func(status int, text string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<!doctype html><html lang=en><meta charset=utf-8><meta name=viewport content=\"width=device-width\"><title>Chess-DB</title><link rel=stylesheet href=/style.css><main class=notice><h1>Chess-DB</h1><p>%s</p><p><a href=\"/\">Back to Chess-DB</a></p></main></html>", text)
	}
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("lichess_state")
	if err != nil || state == "" || cookie.Value != state {
		say(http.StatusBadRequest, "This sign-in does not match the one you started. Go back and start again.")
		return
	}
	pending, ok := h.takeLogin(state)
	if !ok {
		say(http.StatusBadRequest, "This sign-in has expired. Go back and start again.")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		say(http.StatusBadRequest, "Lichess was not connected.")
		return
	}
	h.mu.Lock()
	err = h.perMinute("logins", maxLoginsPerMinute, "sign-ins")
	h.mu.Unlock()
	if err != nil { // anyone can come here, so this protects Lichess
		say(http.StatusTooManyRequests, "Too many people are signing in right now. Go back and try again in a minute.")
		return
	}
	id, err := h.finishLogin(r.Context(), pending, code)
	if err == nil && h.hosted() {
		var session string
		if session, err = h.startSession(r.Context(), id); err == nil {
			http.SetCookie(w, &http.Cookie{Name: h.cookie(), Value: session, Path: "/", MaxAge: int(sessionTime.Seconds()),
				HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
		}
	}
	if errors.Is(err, errClosed) {
		say(http.StatusForbidden, "This server is for invited Lichess accounts only. Ask the person who runs it.")
		return
	}
	if err != nil {
		log.Printf("connect Lichess: %v", err)
		say(http.StatusBadGateway, "Lichess did not complete the sign-in. Go back and try again.")
		return
	}
	// Not a redirect: a browser would not send a strict cookie after coming from Lichess.
	w.Header().Set("Refresh", "0; url=/")
	say(http.StatusOK, "Lichess is connected.")
}

func (h handler) logout(w http.ResponseWriter, r *http.Request, a account) error {
	if !h.hosted() {
		if err := h.disconnect(r.Context(), a); err != nil {
			return err
		}
		return done(w)
	}
	c, err := r.Cookie(h.cookie())
	if err != nil {
		return errSignIn
	}
	if err := h.endSession(r.Context(), c.Value); err != nil {
		return err
	}
	h.lock(a.ID, "")
	http.SetCookie(w, &http.Cookie{Name: h.cookie(), Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	return done(w)
}

func (h handler) accept(w http.ResponseWriter, r *http.Request, a account) error {
	if _, err := h.db.ExecContext(r.Context(), `UPDATE accounts SET accepted = $1 WHERE id = $2`, h.now().Unix(), a.ID); err != nil {
		return err
	}
	return done(w)
}

// settings changes those that are in the request.
func (h handler) settings(w http.ResponseWriter, r *http.Request, a account) error {
	var in struct{ BigGames, AutoLock *int }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	if n := in.BigGames; n != nil && (*n < blockGames || *n > h.limits.UserGames) {
		return &Error{Status: http.StatusBadRequest, Message: fmt.Sprintf("choose between %d and %d games a day", blockGames, h.limits.UserGames)}
	}
	if n := in.AutoLock; n != nil && *n != 0 && (*n < minAutoLock || *n > maxAutoLock) {
		return &Error{Status: http.StatusBadRequest, Message: fmt.Sprintf("choose between %d and %d minutes, or 0 for never", minAutoLock, maxAutoLock)}
	}
	if _, err := h.db.ExecContext(r.Context(), `UPDATE accounts SET budget = coalesce($1, budget), auto_lock = coalesce($2, auto_lock) WHERE id = $3`,
		in.BigGames, in.AutoLock, a.ID); err != nil {
		return err
	}
	h.wake()
	return done(w)
}

func (h handler) showAccount(w http.ResponseWriter, r *http.Request, a account) error {
	session := ""
	if c, err := r.Cookie(h.cookie()); err == nil && h.hosted() {
		session = c.Value
	}
	view, err := h.accountView(r.Context(), a, session)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, view)
}

// signOutEverywhere ends every session of the account, this one too.
func (h handler) signOutEverywhere(w http.ResponseWriter, r *http.Request, a account) error {
	if _, err := h.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE account = $1`, a.ID); err != nil {
		return err
	}
	h.lock(a.ID, "")
	return done(w)
}

func (h handler) removeAccount(w http.ResponseWriter, r *http.Request, a account) error {
	var in struct{ Name string }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	if !strings.EqualFold(in.Name, a.Name) {
		return &Error{Status: http.StatusBadRequest, Message: "the name does not match, so nothing was deleted"}
	}
	if err := h.deleteAccount(r.Context(), a); err != nil {
		return err
	}
	return done(w)
}

func (h handler) job(w http.ResponseWriter, r *http.Request, a account) (err error) {
	id := r.PathValue("job")
	switch r.PathValue("action") {
	case "pause":
		err = h.pauseJob(r.Context(), a, id, true)
	case "resume":
		err = h.pauseJob(r.Context(), a, id, false)
	case "cancel":
		err = h.cancelJob(r.Context(), a, id)
	default:
		err = errNotFound
	}
	if err != nil {
		return err
	}
	return done(w)
}

// ---- Storages ----

func (h handler) create(w http.ResponseWriter, r *http.Request, a account) error {
	var in struct{ Name string }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	id, key, err := h.createStorage(r.Context(), a, in.Name)
	if err != nil {
		return err
	}
	return reply(w, http.StatusCreated, map[string]string{"id": id, "key": key})
}

func (h handler) openAny(w http.ResponseWriter, r *http.Request, a account) error {
	var in struct{ Key, Storage string }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	st, err := h.openStorage(r.Context(), a, in.Key, in.Storage)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]string{"id": st.id})
}

func (h handler) lockOne(w http.ResponseWriter, r *http.Request, a account, id string) error {
	h.lock(a.ID, id)
	return done(w)
}

func (h handler) remove(w http.ResponseWriter, r *http.Request, a account, id string) error {
	var in struct{ Name string }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	games, err := h.deleteStorage(r.Context(), a, id, in.Name)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]int{"games": games})
}

func (h handler) makeAPIKey(w http.ResponseWriter, r *http.Request, a account, id string) error {
	key, err := h.newAPIKey(r.Context(), a, id)
	if err != nil {
		return err
	}
	return reply(w, http.StatusCreated, map[string]string{"key": key})
}

func (h handler) dropAPIKey(w http.ResponseWriter, r *http.Request, a account, id string) error {
	if err := h.revokeAPIKey(r.Context(), a, id); err != nil {
		return err
	}
	return done(w)
}

func (h handler) overview(w http.ResponseWriter, r *http.Request, a account, id string) error {
	view, err := h.storageView(r.Context(), a, id)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, view)
}

// ---- SQL ----

func (h handler) sql(w http.ResponseWriter, r *http.Request, a account, id string) error {
	var in sqlRequest
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	out, err := h.SQL(r.Context(), a, id, in)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, out)
}

func at(r *http.Request) (uint32, error) {
	text := r.URL.Query().Get("at")
	if text == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, &Error{Status: http.StatusBadRequest, Message: "at must be the number of a commit"}
	}
	return uint32(n), nil
}

func (h handler) listTables(w http.ResponseWriter, r *http.Request, a account, id string) error {
	seq, err := at(r)
	if err != nil {
		return err
	}
	list, err := h.tables(r.Context(), a, id, seq)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"tables": list})
}

// export returns the database as a SQLite file.
func (h handler) export(w http.ResponseWriter, r *http.Request, a account, id string) error {
	seq, err := at(r)
	if err != nil {
		return err
	}
	st, err := h.loaded(a.ID, id)
	if err != nil {
		return err
	}
	now := st.state.Load()
	image, name := now.image, now.name
	if seq > 0 {
		if image, err = h.imageAt(st, seq); err != nil {
			return err
		}
		name = fmt.Sprintf("%s-commit-%d", name, seq)
	}
	return attachment(w, name+".sqlite", "application/vnd.sqlite3", image)
}

func (h handler) history(w http.ResponseWriter, r *http.Request, a account, id string) error {
	st, err := h.loaded(a.ID, id)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"commits": st.state.Load().history})
}

func (h handler) restoreCommit(w http.ResponseWriter, r *http.Request, a account, id string) error {
	var in struct{ Commit uint32 }
	if err := h.json(w, r, &in); err != nil {
		return err
	}
	c, err := h.restore(r.Context(), a, id, in.Commit)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, c)
}

// ---- Files ----

func attachment(w http.ResponseWriter, name, contentType string, data []byte) error {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
	return nil
}

func (h handler) list(w http.ResponseWriter, r *http.Request, a account, id string) error {
	files, err := h.listFiles(r.Context(), a, id, r.URL.Query().Get("prefix"))
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"files": files})
}

func (h handler) put(w http.ResponseWriter, r *http.Request, a account, id string) error {
	data, err := h.body(w, r, MaxFileBytes)
	if err != nil {
		return err
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	query := r.URL.Query()
	dry := query.Get("dry") == "1"
	out, err := h.putFile(r.Context(), a, id, r.PathValue("name"), contentType, data, dry, query.Get("queue") == "1")
	if err != nil {
		return err
	}
	status := http.StatusOK
	switch {
	case dry:
	case out.Direct && !out.Replaces:
		status = http.StatusCreated
	case !out.Direct:
		status = http.StatusAccepted
	}
	return reply(w, status, out)
}

func (h handler) get(w http.ResponseWriter, r *http.Request, a account, id string) error {
	f, data, uploading, err := h.readFile(r.Context(), a, id, r.PathValue("name"))
	if err != nil {
		return err
	}
	if uploading {
		w.Header().Set("X-Chess-DB-Uploading", "1")
	}
	return attachment(w, f.Name, f.Type, data)
}

func (h handler) deleteOne(w http.ResponseWriter, r *http.Request, a account, id string) error {
	if err := h.deleteFile(r.Context(), a, id, r.PathValue("name")); err != nil {
		return err
	}
	return done(w)
}

// ---- Games ----

func (h handler) listBlocks(w http.ResponseWriter, r *http.Request, a account, id string) error {
	list, err := h.blocks(r.Context(), a, id)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"blocks": list})
}

type gameView struct {
	BitOffset int          `json:"bitOffset"`
	Result    string       `json:"result"`
	PGN       string       `json:"pgn"`
	Moves     []codec.Move `json:"moves"`
}

func showGames(w http.ResponseWriter, traces []codec.GameTrace) error {
	list := make([]gameView, len(traces))
	for i, t := range traces {
		list[i] = gameView(t)
	}
	return reply(w, http.StatusOK, map[string]any{"games": list})
}

// try shows a short text as a game. Nothing is stored, and anyone may ask.
func (h handler) try(w http.ResponseWriter, r *http.Request) {
	text, err := h.body(w, r, maxTry)
	if err == nil && len(text) == 0 {
		err = &Error{Status: http.StatusBadRequest, Message: "send a text"}
	}
	if err != nil {
		fail(w, err)
		return
	}
	traces, err := codec.Trace(codec.Join(codec.Encode(text)), nil)
	if err != nil {
		fail(w, err)
		return
	}
	showGames(w, traces)
}

func (h handler) showBlock(w http.ResponseWriter, r *http.Request, a account, id string) error {
	traces, err := h.games(r.Context(), a, id, r.PathValue("block"))
	if err != nil {
		return err
	}
	return showGames(w, traces)
}
