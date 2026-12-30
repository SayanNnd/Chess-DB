package server

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/SayanNnd/Chess-DB/codec"
)

// MaxValueBytes bounds a stored value. shortcut: encoding costs about 25
// microseconds per half-move, so raise this only with a faster move generator.
// The web UI repeats the limit in app.js and index.html.
const MaxValueBytes = 64 << 10

//go:embed web
var webFiles embed.FS

var validKey = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type handler struct{ store *Store }

// NewHandler serves the HTTP API and the web UI.
func NewHandler(store *Store) http.Handler {
	h := handler{store}
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /v1/keys", h.auth(h.list))
	mux.HandleFunc("GET /v1/lichess", h.auth(h.lichessStatus))
	mux.HandleFunc("POST /v1/lichess", h.auth(h.lichessConnect))
	mux.HandleFunc("DELETE /v1/lichess", h.auth(h.lichessDisconnect))
	mux.HandleFunc("GET "+callbackPath, h.lichessCallback)
	mux.HandleFunc("PUT /v1/keys/{key}", h.keyed(h.put))
	mux.HandleFunc("GET /v1/keys/{key}", h.keyed(h.get))
	mux.HandleFunc("DELETE /v1/keys/{key}", h.keyed(h.delete))
	mux.HandleFunc("GET /v1/keys/{key}/games/{n}", h.keyed(h.game))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
			w.Header().Set("Cache-Control", "no-store")
			// ServeMux would redirect keys such as ".." instead of rejecting them.
			if path.Clean(r.URL.Path) != r.URL.Path {
				fail(w, http.StatusBadRequest, "malformed key")
				return
			}
		} else {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}

func (h handler) auth(next func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		project, err := h.store.Authenticate(r.Context(), token)
		if errors.Is(err, ErrNotFound) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "missing or invalid token")
			return
		}
		if err != nil {
			internal(w, "authenticate", err)
			return
		}
		next(w, r, project)
	}
}

func (h handler) keyed(next func(http.ResponseWriter, *http.Request, int64, string)) http.HandlerFunc {
	return h.auth(func(w http.ResponseWriter, r *http.Request, project int64) {
		key := r.PathValue("key")
		if !validKey.MatchString(key) {
			fail(w, http.StatusBadRequest, "key must match [A-Za-z0-9._:-]{1,128} and not be . or ..")
			return
		}
		next(w, r, project, key)
	})
}

func internal(w http.ResponseWriter, action string, err error) {
	log.Printf("%s: %v", action, err)
	if !explained(w, err) {
		fail(w, http.StatusInternalServerError, "internal error")
	}
}

// explained answers with an error that is meant for the client.
func explained(w http.ResponseWriter, err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	if e == errRateLimited {
		w.Header().Set("Retry-After", "60")
	}
	fail(w, e.Status, e.Message)
	return true
}

func readFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	if explained(w, err) {
		return
	}
	log.Printf("read value: %v", err)
	fail(w, http.StatusInternalServerError, "stored games are missing or corrupt")
}

func (h handler) put(w http.ResponseWriter, r *http.Request, project int64, key string) {
	target := r.URL.Query().Get("store")
	if target == "" {
		target = "local"
		if _, err := h.store.lichess.account(project); !errors.Is(err, errNotConnected) {
			target = "lichess"
		}
	}
	if target != "local" && target != "lichess" {
		fail(w, http.StatusBadRequest, "store must be local or lichess")
		return
	}
	value, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxValueBytes))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		fail(w, http.StatusRequestEntityTooLarge, "value exceeds "+strconv.Itoa(MaxValueBytes)+" bytes")
		return
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "could not read the request body")
		return
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	created, err := h.store.Put(r.Context(), project, key, contentType, value, target == "lichess")
	if err != nil {
		internal(w, "store value", err)
		return
	}
	if created {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h handler) get(w http.ResponseWriter, r *http.Request, project int64, key string) {
	value, contentType, err := h.store.Get(r.Context(), project, key)
	if err != nil {
		readFailed(w, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(value)))
	w.Write(value)
}

func (h handler) delete(w http.ResponseWriter, r *http.Request, project int64, key string) {
	if err := h.store.Delete(r.Context(), project, key); err != nil {
		internal(w, "delete value", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h handler) list(w http.ResponseWriter, r *http.Request, project int64) {
	entries, err := h.store.List(r.Context(), project)
	if err != nil {
		internal(w, "list keys", err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"keys": entries})
}

func (h handler) game(w http.ResponseWriter, r *http.Request, project int64, key string) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		fail(w, http.StatusBadRequest, "game must be a number")
		return
	}
	trace, err := h.store.Game(r.Context(), project, key, n)
	if err != nil {
		readFailed(w, err)
		return
	}
	reply(w, http.StatusOK, struct {
		Key       string       `json:"key"`
		Game      int          `json:"game"`
		Games     int          `json:"games"`
		BitOffset int          `json:"bitOffset"`
		Result    string       `json:"result"`
		PGN       string       `json:"pgn"`
		Moves     []codec.Move `json:"moves"`
	}{key, n, trace.Games, trace.BitOffset, trace.Result, trace.PGN, trace.Moves})
}

const callbackPath = "/lichess/callback"

func (h handler) lichessStatus(w http.ResponseWriter, r *http.Request, project int64) {
	a, err := h.store.lichess.account(project)
	if err != nil && !errors.Is(err, errNotConnected) {
		internal(w, "read Lichess account", err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"connected": err == nil, "user": a.User, "maxBytes": MaxLichessBytes})
}

func (h handler) lichessConnect(w http.ResponseWriter, r *http.Request, project int64) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	state, link := h.store.lichess.startLogin(project, scheme+"://"+r.Host+callbackPath)
	// The cookie ties the login to this browser, so a forwarded link cannot
	// attach someone else's Lichess account.
	http.SetCookie(w, &http.Cookie{Name: "lichess_state", Value: state, Path: callbackPath, MaxAge: 600,
		HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode})
	reply(w, http.StatusOK, map[string]string{"url": link})
}

func (h handler) lichessDisconnect(w http.ResponseWriter, r *http.Request, project int64) {
	if err := h.store.lichess.disconnect(r.Context(), project); err != nil {
		internal(w, "disconnect Lichess", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h handler) lichessCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{Name: "lichess_state", Path: callbackPath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	query := r.URL.Query()
	state := query.Get("state")
	cookie, err := r.Cookie("lichess_state")
	if err != nil || state == "" || cookie.Value != state {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "This login does not match the one you started. Go back to Chess-DB and connect again.\n")
		return
	}
	login, ok := h.store.lichess.takeLogin(state)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "This login has expired. Go back to Chess-DB and connect again.\n")
		return
	}
	if query.Get("code") == "" {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "Lichess was not connected. You can close this tab.\n")
		return
	}
	if err := h.store.lichess.finishLogin(r.Context(), login, query.Get("code")); err != nil {
		log.Printf("connect Lichess: %v", err)
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "Lichess did not complete the login. Go back to Chess-DB and connect again.\n")
		return
	}
	io.WriteString(w, "Lichess is connected. You can close this tab and return to Chess-DB.\n")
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
