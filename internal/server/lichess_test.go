package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChapter struct{ id, pgn string }

// fakeLichess imitates the API as its open source code and docs describe it.
// It rejects anything the real one would: bad PKCE, wrong scope or token,
// parallel requests, or a missing User-Agent.
type fakeLichess struct {
	t        *testing.T
	url      string
	inFlight atomic.Int32

	mu        sync.Mutex
	token     string
	challenge string
	studies   map[string][]fakeChapter
	next      int
	calls     []string
	acceptMax int                     // import at most this many games, 0 for all
	mangle    func(pgn string) string // changes what export returns
	fail      map[string]int          // status by "METHOD path-prefix"
}

func newFakeLichess(t *testing.T) *fakeLichess {
	f := &fakeLichess{t: t, studies: map[string][]fakeChapter{}, fail: map[string]int{}}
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

// ours lists the imported chapters of every study.
func (f *fakeLichess) ours() (games []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, chapters := range f.studies {
		for _, c := range chapters {
			if strings.Contains(c.pgn, `[Event "Chess-DB"]`) {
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
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {"thecode"}, "state": {q.Get("state")}}.Encode(), 303)
		return
	}
	if !strings.Contains(r.Header.Get("User-Agent"), "Chess-DB") {
		f.t.Errorf("%s: User-Agent %q", call, r.Header.Get("User-Agent"))
	}
	for prefix, status := range f.fail {
		if strings.HasPrefix(call, prefix) {
			w.WriteHeader(status)
			return
		}
	}
	if call == "POST /api/token" {
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "thecode" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			w.WriteHeader(400)
			return
		}
		f.token = "lio_" + f.id()
		json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "access_token": f.token, "expires_in": 31536000})
		return
	}
	if f.token == "" || r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(401)
		return
	}
	study, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/study/"), "/")
	switch {
	case call == "GET /api/account":
		io.WriteString(w, `{"id":"tester","username":"Tester"}`)
	case call == "DELETE /api/token":
		f.token = ""
		w.WriteHeader(204)
	case call == "POST /api/study":
		if r.Form.Get("visibility") != "private" || r.Form.Get("shareable") != "owner" || !strings.HasPrefix(r.Form.Get("name"), "Chess-DB") {
			f.t.Errorf("study settings %v", r.Form)
		}
		id := f.id()
		f.studies[id] = []fakeChapter{{f.id(), "[Event \"Chess-DB data: Chapter 1\"]\n\n *"}}
		json.NewEncoder(w).Encode(map[string]string{"id": id})
	case r.Method == "POST" && rest == "import-pgn" && f.studies[study] != nil:
		type chapter struct {
			ID string `json:"id"`
		}
		var added []chapter
		var problem any
		for _, g := range strings.Split(strings.TrimSpace(r.Form.Get("pgn")), "\n\n[") {
			if len(f.studies[study]) >= 64 || f.acceptMax > 0 && len(added) == f.acceptMax {
				problem = "Too many chapters"
				break
			}
			c := fakeChapter{f.id(), "[" + strings.TrimPrefix(g, "[")}
			f.studies[study] = append(f.studies[study], c)
			added = append(added, chapter{c.id})
		}
		json.NewEncoder(w).Encode(map[string]any{"chapters": added, "error": problem})
	case r.Method == "GET" && strings.HasSuffix(study, ".pgn") && f.studies[strings.TrimSuffix(study, ".pgn")] != nil:
		study = strings.TrimSuffix(study, ".pgn")
		var out strings.Builder
		for _, c := range f.studies[study] {
			// Lichess drops unknown tags, adds its own and may add comments.
			tags, moves, _ := strings.Cut(c.pgn, "\n\n")
			tags = unknownTag.ReplaceAllString(tags+"\n", "")
			tags += fmt.Sprintf("[Variant \"Standard\"]\n[ECO \"A00\"]\n[Opening \"Test\"]\n[StudyName \"Chess-DB data\"]\n[ChapterURL \"https://lichess.org/study/%s/%s\"]\n", study, c.id)
			moves = moveNumber.ReplaceAllString(moves, " { [%clk 0:01:00] } $1. ")
			out.WriteString(tags + "\n" + moves + "\n\n\n")
		}
		text := out.String()
		if f.mangle != nil {
			text = f.mangle(text)
		}
		io.WriteString(w, text)
	case r.Method == "DELETE" && f.studies[study] != nil:
		f.studies[study] = slices.DeleteFunc(f.studies[study], func(c fakeChapter) bool { return c.id == rest })
		if len(f.studies[study]) == 0 {
			f.studies[study] = []fakeChapter{{f.id(), " *"}}
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

// browser follows the login like a user would and returns the final page.
func (e *env) login(token string) (*http.Client, string) {
	e.t.Helper()
	status, body, header := e.do(token, "POST", "/v1/lichess", "")
	var out struct{ URL string }
	if err := json.Unmarshal([]byte(body), &out); status != 200 || err != nil {
		e.t.Fatalf("start login: %d %s", status, body)
	}
	cookie, _, _ := strings.Cut(header.Get("Set-Cookie"), ";")
	return &http.Client{CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		r.Header.Set("Cookie", cookie)
		return nil
	}}, out.URL
}

func open(t *testing.T, client *http.Client, link string) (int, string) {
	t.Helper()
	res, err := client.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func startLinked(t *testing.T) (*env, *fakeLichess, string) {
	t.Helper()
	f := newFakeLichess(t)
	e := start(t, t.TempDir())
	e.store.lichess.base = f.url
	token := e.token("a")
	client, link := e.login(token)
	if status, body := open(t, client, link); status != 200 {
		t.Fatalf("login: %d %s", status, body)
	}
	return e, f, token
}

func changedMove(pgn string) string {
	return regexp.MustCompile(`(?m)^1\. \S+`).ReplaceAllString(pgn, "1. a3")
}

func TestLichessRoundTrip(t *testing.T) {
	e, f, token := startLinked(t)
	// Holds checkmates, a stalemate and unfinished games.
	value := strings.Repeat("ad", 300) + strings.Repeat("v", 300)
	e.want(token, "PUT", user, strings.Repeat("v", 300), 201, "")
	if all := strings.Join(f.ours(), "\n"); !strings.Contains(all, `"1/2-1/2"`) {
		t.Fatal("test value has no drawn game")
	}
	e.want(token, "GET", user, "", 200, strings.Repeat("v", 300))
	e.want(token, "PUT", user, value, 204, "")
	all := f.ours()
	if !strings.Contains(strings.Join(all, "\n"), "#") {
		t.Fatal("test value has no checkmate")
	}
	e.want(token, "GET", user, "", 200, value)
	e.want(token, "GET", user+"/games/1", "", 200, "")
	e.want(token, "PUT", "/v1/keys/other", "x", 201, "")
	e.want(token, "PUT", "/v1/keys/here?store=local", "local", 201, "")

	// The index alone finds everything again after a restart.
	e.stop()
	e = start(t, e.dir)
	e.store.lichess.base = f.url
	e.want(token, "GET", user, "", 200, value)
	e.want(token, "GET", "/v1/keys/here", "", 200, "local")
	if _, list, _ := e.do(token, "GET", "/v1/keys", ""); strings.Count(list, `"store":"lichess"`) != 2 || strings.Count(list, `"store":"local"`) != 1 {
		t.Fatal(list)
	}

	// A chapter the user added to our study by hand survives.
	f.set(func() {
		for id := range f.studies {
			f.studies[id] = append(f.studies[id], fakeChapter{f.id(), "[Event \"Mine\"]\n\n1. e4 *"})
		}
	})
	studies := len(f.studies)
	e.want(token, "DELETE", user, "", 204, "")
	e.want(token, "DELETE", "/v1/keys/other", "", 204, "")
	e.want(token, "GET", user, "", 404, "")
	if left := f.ours(); len(left) != 0 {
		t.Fatalf("%d chapters left behind", len(left))
	}
	mine := 0
	for _, chapters := range f.studies {
		for _, c := range chapters {
			if strings.Contains(c.pgn, "Mine") {
				mine++
			}
		}
	}
	if mine != studies {
		t.Fatalf("%d of %d user chapters left", mine, studies)
	}
	e.want(token, "PUT", user, "again", 201, "")
	if len(f.studies) != studies {
		t.Fatal("emptied study not reused")
	}
}

func TestLichessFailedReplaceKeepsOldValue(t *testing.T) {
	big := strings.Repeat("new", 200)
	for name, c := range map[string]struct {
		breakIt func(f *fakeLichess)
		status  int
	}{
		"partial import": {func(f *fakeLichess) { f.acceptMax = 2 }, 502},
		"import refused": {func(f *fakeLichess) { f.fail["POST /api/study/"] = 500 }, 502},
		"rate limited":   {func(f *fakeLichess) { f.fail["POST /api/study/"] = 429 }, 503},
		"unreadable":     {func(f *fakeLichess) { f.fail["GET /api/study/"] = 500 }, 502},
		"altered": {func(f *fakeLichess) {
			f.mangle = changedMove
		}, 500},
	} {
		t.Run(name, func(t *testing.T) {
			e, f, token := startLinked(t)
			e.want(token, "PUT", user, "old", 201, "")
			f.set(func() { c.breakIt(f) })
			e.want(token, "PUT", user, big, c.status, "")
			f.set(func() { f.acceptMax, f.mangle, f.fail = 0, nil, map[string]int{} })
			e.store.lichess.blockedUntil = time.Time{}
			e.want(token, "GET", user, "", 200, "old")
			// The next write clears any leftovers and works.
			e.want(token, "PUT", user, big, 204, "")
			e.want(token, "GET", user, "", 200, big)
		})
	}
}

func TestLichessRateLimit(t *testing.T) {
	e, f, token := startLinked(t)
	e.want(token, "PUT", user, "v", 201, "")
	f.set(func() { f.fail["GET "] = 429 })
	status, _, header := e.do(token, "GET", user, "")
	if status != 503 || header.Get("Retry-After") != "60" {
		t.Fatalf("%d, Retry-After %q", status, header.Get("Retry-After"))
	}
	f.set(func() { f.fail = map[string]int{} })
	before := f.count("")
	e.want(token, "GET", user, "", 503, "")
	if wait := time.Until(e.store.lichess.blockedUntil); wait < 55*time.Second || f.count("") != before {
		t.Fatalf("pause %v, %d extra calls", wait, f.count("")-before)
	}
	e.store.lichess.blockedUntil = time.Now()
	e.want(token, "GET", user, "", 200, "v")
}

func TestLichessTamperedOrRevoked(t *testing.T) {
	e, f, token := startLinked(t)
	value := strings.Repeat("v", 300)
	e.want(token, "PUT", user, value, 201, "")
	for name, mangle := range map[string]func(string) string{
		"changed move":    changedMove,
		"missing chapter": func(p string) string { return p[:strings.LastIndex(p, "[Event")] },
	} {
		f.set(func() { f.mangle = mangle })
		status, body, _ := e.do(token, "GET", user, "")
		if status != 500 || strings.Contains(body, "vvv") {
			t.Fatalf("%s: %d %s", name, status, body)
		}
	}
	f.set(func() { f.mangle = nil; f.token = "" })
	status, body, _ := e.do(token, "GET", user, "")
	if status != 502 || !strings.Contains(body, "reconnect") {
		t.Fatalf("revoked: %d %s", status, body)
	}
	e.want(token, "DELETE", user, "", 502, "")
	client, link := e.login(token)
	open(t, client, link)
	e.want(token, "GET", user, "", 200, value)
}

func TestLichessValueTooLarge(t *testing.T) {
	e, f, token := startLinked(t)
	before := f.count("")
	e.want(token, "PUT", user, strings.Repeat("v", MaxLichessBytes+1), 413, "")
	e.want(token, "PUT", user, strings.Repeat("\x00", MaxLichessBytes), 413, "") // too many short games
	if f.count("") != before {
		t.Fatal("contacted Lichess for a value that does not fit")
	}
	e.want(token, "PUT", user+"?store=elsewhere", "v", 400, "")
}

func TestLichessLogin(t *testing.T) {
	f := newFakeLichess(t)
	e := start(t, t.TempDir())
	e.store.lichess.base = f.url
	token, other := e.token("a"), e.token("b")
	e.want("", "POST", "/v1/lichess", "", 401, "")
	e.want(token, "PUT", user+"?store=lichess", "v", 409, "")

	client, link := e.login(token)
	u, _ := url.Parse(link)
	callback := e.web.URL + callbackPath + "?code=thecode&state="
	if status, _ := open(t, http.DefaultClient, callback+u.Query().Get("state")); status != 400 {
		t.Fatalf("login finished in another browser: %d", status)
	}
	if status, _ := open(t, client, callback+"forged"); status != 400 {
		t.Fatalf("forged state: %d", status)
	}
	if n := f.count("POST /api/token"); n != 0 {
		t.Fatalf("%d token requests for bad logins", n)
	}
	if status, body := open(t, client, link); status != 200 {
		t.Fatalf("login: %d %s", status, body)
	}
	if status, _ := open(t, client, link); status != 400 {
		t.Fatalf("state used twice: %d", status)
	}

	secret := f.token
	_, body, _ := e.do(token, "GET", "/v1/lichess", "")
	if !strings.Contains(body, `"connected":true`) || !strings.Contains(body, "Tester") || strings.Contains(body, secret) {
		t.Fatal(body)
	}
	if _, body, _ := e.do(other, "GET", "/v1/lichess", ""); !strings.Contains(body, `"connected":false`) {
		t.Fatalf("another project sees the account: %s", body)
	}
	files, _ := filepath.Glob(filepath.Join(e.dir, "*"))
	for _, file := range files {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), secret) && os.PathSeparator == '\\' {
			t.Fatalf("%s holds the token in plain text", file)
		}
	}
	backup := filepath.Join(t.TempDir(), "copy")
	if err := e.store.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if found, _ := filepath.Glob(filepath.Join(backup, "*.token")); len(found) != 0 {
		t.Fatal("backup holds the Lichess token")
	}

	e.want(token, "DELETE", "/v1/lichess", "", 204, "")
	if f.token != "" {
		t.Fatal("token not revoked at Lichess")
	}
	if found, _ := filepath.Glob(filepath.Join(e.dir, "*.token")); len(found) != 0 {
		t.Fatal("token file left behind")
	}
}
