package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChapter struct{ id, pgn string }

type fakeStudy struct {
	name, owner string
	chapters    []fakeChapter
}

// fakeLichess imitates the API as its open source code and docs describe it.
// It rejects what the real one would: bad PKCE, wrong scope or token, other
// people's private studies, parallel requests, or a missing User-Agent.
type fakeLichess struct {
	t        testing.TB
	url      string
	inFlight atomic.Int32

	mu        sync.Mutex
	user      string            // who signs in next
	tokens    map[string]string // token to username
	challenge string
	studies   map[string]*fakeStudy
	next      int
	calls     []string
	acceptMax int                     // import at most this many games, 0 for all
	mangle    func(pgn string) string // changes what export returns
	fail      map[string]int          // status by "METHOD path-prefix"
	failAfter int                     // the fail rules start after this many calls that match
}

func newFakeLichess(t testing.TB) *fakeLichess {
	f := &fakeLichess{t: t, user: "Tester", tokens: map[string]string{}, studies: map[string]*fakeStudy{}, fail: map[string]int{}}
	web := httptest.NewServer(f)
	t.Cleanup(web.Close)
	f.url = web.URL
	return f
}

func (f *fakeLichess) id() string { f.next++; return fmt.Sprintf("id%06d", f.next) }

func (f *fakeLichess) set(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

func (f *fakeLichess) count(prefix string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// ours lists the games this app imported.
func (f *fakeLichess) ours() (games []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.studies {
		for _, c := range s.chapters {
			if ourEvent.MatchString(c.pgn) {
				games = append(games, c.pgn)
			}
		}
	}
	return games
}

var unknownTag = regexp.MustCompile(`(?m)^\[\w+ "(\?|)"\]\n`)
var moveNumber = regexp.MustCompile(` (\d+)\. `)

func (f *fakeLichess) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.inFlight.Add(1) > 1 {
		f.t.Error("parallel requests to Lichess")
	}
	defer f.inFlight.Add(-1)
	f.mu.Lock()
	defer f.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, call)
	r.ParseForm()

	if r.URL.Path == "/oauth" { // the browser, after the user allowed access
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("scope") != "study:read study:write" {
			w.WriteHeader(400)
			return
		}
		f.challenge = q.Get("code_challenge")
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {"code-" + f.user}, "state": {q.Get("state")}}.Encode(), 303)
		return
	}
	if !strings.Contains(r.Header.Get("User-Agent"), "github.com/SayanNnd/Chess-DB") {
		f.t.Errorf("%s: User-Agent %q", call, r.Header.Get("User-Agent"))
	}
	for prefix, status := range f.fail {
		if strings.HasPrefix(call, prefix) {
			if f.failAfter > 0 {
				f.failAfter--
				continue
			}
			w.WriteHeader(status)
			return
		}
	}
	if call == "POST /api/token" {
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		user, ok := strings.CutPrefix(r.Form.Get("code"), "code-")
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			w.WriteHeader(400)
			return
		}
		token := "lio_" + f.id()
		f.tokens[token] = user
		json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "access_token": token, "expires_in": 31536000})
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	user := f.tokens[token]
	if user == "" {
		w.WriteHeader(401)
		return
	}
	study, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/study/"), "/")
	study, export := strings.CutSuffix(study, ".pgn")
	s := f.studies[study]
	if s != nil && s.owner != user {
		s = nil
	}
	switch {
	case call == "GET /api/account":
		json.NewEncoder(w).Encode(map[string]string{"id": strings.ToLower(user), "username": user})
	case call == "DELETE /api/token":
		delete(f.tokens, token)
		w.WriteHeader(204)
	case call == "GET /api/study/by/"+strings.ToLower(user):
		for id, s := range f.studies {
			if s.owner == user {
				json.NewEncoder(w).Encode(map[string]any{"id": id, "name": s.name, "createdAt": 1, "updatedAt": 2})
			}
		}
	case call == "POST /api/study":
		if r.Form.Get("visibility") != "private" || r.Form.Get("shareable") != "owner" || !strings.HasPrefix(r.Form.Get("name"), "Chess-DB") {
			f.t.Errorf("study settings %v", r.Form)
		}
		id := f.id()
		f.studies[id] = &fakeStudy{r.Form.Get("name"), user, []fakeChapter{{f.id(), "[Event \"" + r.Form.Get("name") + ": Chapter 1\"]\n\n *"}}}
		json.NewEncoder(w).Encode(map[string]string{"id": id})
	case r.Method == "POST" && rest == "import-pgn" && s != nil:
		type chapter struct {
			ID string `json:"id"`
		}
		var added []chapter
		var problem any
		for _, g := range strings.Split(strings.TrimSpace(r.Form.Get("pgn")), "\n\n[") {
			if len(s.chapters) >= 64 || f.acceptMax > 0 && len(added) == f.acceptMax {
				problem = "Too many chapters"
				break
			}
			c := fakeChapter{f.id(), "[" + strings.TrimPrefix(g, "[")}
			s.chapters = append(s.chapters, c)
			added = append(added, chapter{c.id})
		}
		json.NewEncoder(w).Encode(map[string]any{"chapters": added, "error": problem})
	case r.Method == "GET" && export && s != nil:
		var out strings.Builder
		for _, c := range s.chapters {
			// Lichess drops unknown tags, adds its own and may add comments.
			tags, moves, _ := strings.Cut(c.pgn, "\n\n")
			tags = unknownTag.ReplaceAllString(tags+"\n", "")
			tags += fmt.Sprintf("[Variant \"Standard\"]\n[ECO \"A00\"]\n[Opening \"Test\"]\n[StudyName \"%s\"]\n[ChapterURL \"https://lichess.org/study/%s/%s\"]\n", s.name, study, c.id)
			moves = moveNumber.ReplaceAllString(moves, " { [%clk 0:01:00] } $1. ")
			out.WriteString(tags + "\n" + moves + "\n\n\n")
		}
		text := out.String()
		if f.mangle != nil {
			text = f.mangle(text)
		}
		io.WriteString(w, text)
	case r.Method == "DELETE" && s != nil:
		s.chapters = slices.DeleteFunc(s.chapters, func(c fakeChapter) bool { return c.id == rest })
		if len(s.chapters) == 0 {
			s.chapters = []fakeChapter{{f.id(), " *"}}
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func changedMove(pgn string) string {
	return regexp.MustCompile(`(?m)^1\. \S+`).ReplaceAllString(pgn, "1. a3")
}

// ---- The server under test ----

type env struct {
	t       testing.TB
	f       *fakeLichess
	config  Config
	store   *Store
	web     *httptest.Server
	clock   atomic.Int64 // seconds since the test started
	cookies map[string]string
	user    string // whose session to send when hosted
}

var testStart = time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)

func start(t testing.TB, change ...func(*Config)) *env {
	t.Helper()
	f := newFakeLichess(t)
	e := &env{t: t, f: f, cookies: map[string]string{}, config: Config{Dir: t.TempDir(), LichessURL: f.url, Limits: DefaultLimits}}
	for _, c := range change {
		c(&e.config)
	}
	e.boot()
	t.Cleanup(func() { e.stop() })
	return e
}

func (e *env) boot() {
	e.t.Helper()
	store, err := Open(e.config)
	if err != nil {
		e.t.Fatal(err)
	}
	store.now = func() time.Time { return testStart.Add(time.Duration(e.clock.Load()) * time.Second) }
	store.lichess.now = store.now
	e.store, e.web = store, httptest.NewServer(NewHandler(store))
}

func (e *env) stop() { e.web.Close(); e.store.Close() }

func (e *env) restart() { e.t.Helper(); e.stop(); e.boot() }

func (e *env) sleep(d time.Duration) { e.clock.Add(int64(d / time.Second)) }

// linked starts a local server with a connected account that accepted the notice.
func linked(t testing.TB, change ...func(*Config)) *env {
	t.Helper()
	e := start(t, change...)
	e.connect("Tester")
	return e
}

func (e *env) connect(user string) {
	e.t.Helper()
	if status, page := e.login(user); status != 200 {
		e.t.Fatalf("login: %d %s", status, page)
	}
	e.want("POST", "/v1/accept", nil, 204)
}

func (e *env) login(user string) (int, string) {
	e.t.Helper()
	e.f.set(func() { e.f.user = user })
	e.user = user
	res := e.send("POST", "/v1/login", nil, nil)
	var out struct{ URL string }
	json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	cookie, _, _ := strings.Cut(res.Header.Get("Set-Cookie"), ";")
	// Follow the browser: Lichess, then back to the callback.
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(out.URL)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	back, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	res = e.send("GET", back.RequestURI(), nil, http.Header{"Cookie": {cookie}})
	defer res.Body.Close()
	page, _ := io.ReadAll(res.Body)
	for _, c := range res.Cookies() {
		if strings.HasSuffix(c.Name, "session") {
			e.cookies[user] = c.Name + "=" + c.Value
		}
	}
	return res.StatusCode, string(page)
}

// send makes a request like the dashboard. A []byte body goes out as it is, others as JSON.
func (e *env) send(method, path string, body any, header http.Header) *http.Response {
	e.t.Helper()
	data, raw := body.([]byte)
	if !raw && body != nil {
		data, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, e.web.URL+path, bytes.NewReader(data))
	if err != nil {
		e.t.Fatal(err)
	}
	if e.config.ProxyHost != "" {
		req.Host = e.config.ProxyHost
	} else if e.config.PublicURL != "" {
		req.Host = strings.TrimPrefix(e.config.PublicURL, "https://")
	}
	if c := e.cookies[e.user]; c != "" {
		req.Header.Set("Cookie", c)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *env) do(method, path string, body any, header http.Header) (int, string) {
	e.t.Helper()
	res := e.send(method, path, body, header)
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return res.StatusCode, strings.TrimSpace(string(out))
}

func (e *env) want(method, path string, body any, status int, contains ...string) string {
	e.t.Helper()
	got, out := e.do(method, path, body, nil)
	if got != status {
		e.t.Fatalf("%s %s: got %d %.300s, want %d", method, path, got, out, status)
	}
	for _, c := range contains {
		if !strings.Contains(out, c) {
			e.t.Fatalf("%s %s: got %.500s, want %q", method, path, out, c)
		}
	}
	return out
}

func field[T any](t testing.TB, body, name string) (v T) {
	t.Helper()
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &all); err != nil {
		t.Fatalf("%v in %s", err, body)
	}
	if err := json.Unmarshal(all[name], &v); err != nil {
		t.Fatalf("%s: %v in %.300s", name, err, body)
	}
	return v
}

// create makes a storage and returns the path of its API and its key.
func (e *env) create(name string) (path, key string) {
	e.t.Helper()
	out := e.want("POST", "/v1/storages", map[string]string{"name": name}, 201)
	return "/v1/storages/" + field[string](e.t, out, "id"), field[string](e.t, out, "key")
}

func (e *env) sql(path, text string, params ...any) string {
	e.t.Helper()
	return e.want("POST", path+"/sql", map[string]any{"sql": text, "params": params}, 200)
}

func (e *env) rows(path, text string, want string) {
	e.t.Helper()
	out := e.sql(path, text)
	if got := field[[]struct{ Rows json.RawMessage }](e.t, out, "results"); string(got[len(got)-1].Rows) != want {
		e.t.Fatalf("%s: got %s, want %s", text, got[len(got)-1].Rows, want)
	}
}

func (e *env) image(path string) string { e.t.Helper(); return e.want("GET", path+"/export", nil, 200) }

func (e *env) account(name string) account {
	e.t.Helper()
	a, err := e.store.account(context.Background(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

// work lets the worker run until it has nothing to do at this time.
func (e *env) work() {
	e.t.Helper()
	for i := 0; e.store.round(context.Background()); i++ {
		if i > 5000 {
			e.t.Fatal("the worker does not come to an end")
		}
	}
}

func (e *env) number(query string, args ...any) (n int) {
	e.t.Helper()
	if err := e.store.db.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// noise returns bytes that compression cannot shrink.
func noise(n int) []byte {
	value := make([]byte, n)
	rand.New(rand.NewSource(int64(n))).Read(value)
	return value
}
