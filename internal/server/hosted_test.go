package server

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func hostedConfig(c *Config) {
	c.PublicURL, c.Secret, c.Allow = "https://chess.example", testSecret, []string{"Alice", "Bob"}
}

func TestLandingSample(t *testing.T) {
	games, err := codec.Trace(codec.Join(codec.Encode([]byte("Hello, chess"))), nil)
	if err != nil || len(games) != 1 {
		t.Fatalf("sample trace: %v, %d games", err, len(games))
	}
	moves, err := json.Marshal(games[0].Moves)
	if err != nil {
		t.Fatal(err)
	}
	js, err := webFiles.ReadFile("web/sample.js")
	if err != nil || !bytes.Contains(js, moves) {
		t.Fatalf("refresh web/sample.js from the codec trace: %v", err)
	}
}

func TestHostedRefusesToStart(t *testing.T) {
	good := Config{Dir: t.TempDir(), LichessURL: "https://lichess.invalid", Limits: DefaultLimits}
	hostedConfig(&good)
	for name, change := range map[string]func(*Config){
		"plain http":     func(c *Config) { c.PublicURL = "http://chess.example" },
		"a path":         func(c *Config) { c.PublicURL = "https://chess.example/app" },
		"proxy URL":      func(c *Config) { c.ProxyHost = "https://chess-db.onrender.com" },
		"postgres local": func(c *Config) { c.PublicURL = ""; c.DatabaseURL = "postgres://example.invalid/chessdb" },
		"postgres disk":  func(c *Config) { c.DatabaseURL = "postgres://example.invalid/chessdb" },
		"no secret":      func(c *Config) { c.Secret = "" },
		"a short secret": func(c *Config) { c.Secret = "short" },
		"half of S3":     func(c *Config) { c.S3 = S3Config{Endpoint: "https://s3.example"} },
		"S3 over http":   func(c *Config) { c.S3 = S3Config{"http://s3.example", "", "b", "i", "s"} },
		"no limits":      func(c *Config) { c.Limits = Limits{} },
		"over Lichess":   func(c *Config) { c.Limits.UserGames = 1001 },
		"negative cap":   func(c *Config) { c.Limits.ServerGames = -1 },
		"Lichess http":   func(c *Config) { c.LichessURL = "http://lichess.org" },
	} {
		c := good
		change(&c)
		if s, err := Open(c); err == nil {
			s.Close()
			t.Errorf("%s: started", name)
		}
	}
	s, err := Open(good)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestHostedOpenSignIn(t *testing.T) {
	e := start(t, func(c *Config) {
		hostedConfig(c)
		c.Allow = nil
		c.ProxyHost = "chess-db.onrender.com"
	})
	for _, name := range []string{"FirstPlayer", "SecondPlayer"} {
		if status, body := e.login(name); status != 200 {
			t.Fatalf("%s could not connect: %d %s", name, status, body)
		}
		e.want("GET", "/v1/me", nil, 200, `"connected":true`, `"accepted":false`, name)
		e.want("POST", "/v1/storages", map[string]string{"name": "New"}, 403, "fair-use")
	}
}

func TestHostedProxy(t *testing.T) {
	e := start(t, func(c *Config) {
		hostedConfig(c)
		c.PublicURL = "https://chess-db.vercel.app"
		c.ProxyHost = "chess-db.onrender.com"
	})
	for _, test := range []struct {
		host, origin, site string
		want               int
	}{
		{"chess-db.onrender.com", e.config.PublicURL, "same-origin", 200},
		{"chess-db.vercel.app", e.config.PublicURL, "same-origin", 200},
		{"chess-db.onrender.com", "https://chess-db.onrender.com", "same-origin", 403},
		{"chess-db.onrender.com", e.config.PublicURL, "cross-site", 403},
		{"other.onrender.com", e.config.PublicURL, "same-origin", 403},
	} {
		req := httptest.NewRequest("POST", "https://"+test.host+"/v1/login", nil)
		req.Header.Set("Origin", test.origin)
		req.Header.Set("Sec-Fetch-Site", test.site)
		req.Header.Set("X-Forwarded-Host", "other.example")
		res := httptest.NewRecorder()
		NewHandler(e.store).ServeHTTP(res, req)
		if res.Code != test.want {
			t.Fatalf("%+v: got %d, want %d", test, res.Code, test.want)
		}
		if res.Code == 200 {
			target, err := url.Parse(field[string](t, res.Body.String(), "url"))
			if err != nil || target.Query().Get("redirect_uri") != e.config.PublicURL+callbackPath {
				t.Fatal("OAuth callback did not use the public Vercel URL")
			}
			cookies := res.Result().Cookies()
			if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Domain != "" || cookies[0].Path != callbackPath {
				t.Fatal("unexpected OAuth state cookie")
			}
		}
	}
}

func TestHostedAccounts(t *testing.T) {
	e := start(t, hostedConfig)
	e.want("GET", "/v1/me", nil, 200, `"connected":false`, `"hosted":true`)
	if status, page := e.login("Mallory"); status != 403 || !strings.Contains(page, "invited") {
		t.Fatalf("%d %s", status, page)
	}
	if len(e.f.tokens) != 0 {
		t.Error("the token of a stranger was not revoked")
	}
	e.connect("Alice")
	alice, aliceKey := e.create("Alice's")
	e.sql(alice, `CREATE TABLE t (x)`)
	e.want("PUT", alice+"/files/f", []byte("private"), 201)
	e.want("PUT", alice+"/files/big?queue=1", noise(20<<10), 202)
	job := e.job().ID
	block := field[[]blockInfo](t, e.want("GET", alice+"/blocks", nil, 200), "blocks")[0].ID
	aliceMe := e.want("GET", "/v1/me", nil, 200, "Alice")

	e.connect("Bob")
	bob, _ := e.create("Bob's")
	if me := e.want("GET", "/v1/me", nil, 200); strings.Contains(me, "Alice") || strings.Contains(me, job) {
		t.Error("Bob sees Alice")
	}
	reach := func(who string, want map[int]bool) {
		t.Helper()
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"GET", alice, nil}, {"POST", alice + "/sql", map[string]string{"sql": "SELECT * FROM t"}}, {"GET", alice + "/tables", nil},
			{"GET", alice + "/export", nil}, {"GET", alice + "/files", nil}, {"GET", alice + "/files/f", nil}, {"PUT", alice + "/files/f", []byte("x")},
			{"DELETE", alice + "/files/f", nil}, {"GET", alice + "/history", nil}, {"POST", alice + "/restore", map[string]int{"commit": 1}},
			{"GET", alice + "/blocks", nil}, {"GET", alice + "/blocks/" + block, nil}, {"GET", bob + "/blocks/" + block, nil},
			{"POST", alice + "/apikey", nil}, {"DELETE", alice + "/apikey", nil},
			{"DELETE", alice, map[string]string{"name": "Alice's"}}, {"POST", "/v1/open", map[string]string{"key": aliceKey}},
			{"POST", "/v1/jobs/" + job + "/cancel", nil}, {"POST", "/v1/jobs/" + job + "/pause", nil}, {"POST", "/v1/jobs/" + job + "/resume", nil},
		} {
			if status, out := e.do(c.method, c.path, c.body, nil); !want[status] {
				t.Errorf("%s: %s %s: %d %s", who, c.method, c.path, status, out)
			}
		}
	}
	reach("Bob", map[int]bool{404: true, 423: true})
	e.user = "nobody"
	reach("nobody", map[int]bool{401: true})

	e.user = "Alice"
	e.want("POST", alice+"/lock", nil, 204) // Bob locks nothing either way
	e.want("POST", "/v1/open", map[string]string{"key": aliceKey}, 200)
	e.want("GET", alice+"/files/f", nil, 200, "private")
	if me := e.want("GET", "/v1/me", nil, 200); field[[]jobInfo](t, me, "jobs")[0] != field[[]jobInfo](t, aliceMe, "jobs")[0] {
		t.Error("Alice's job changed")
	}

	// Both take turns: neither waits for the other to finish.
	e.user = "Bob"
	e.want("PUT", bob+"/files/big?queue=1", noise(20<<10), 202)
	calls := len(e.f.calls)
	e.store.round(t.Context())
	e.store.round(t.Context())
	owners := ""
	for _, c := range e.f.calls[calls:] {
		if id, ok := strings.CutPrefix(c, "POST /api/study/"); ok {
			owners += e.f.studies[id[:8]].owner[:1]
		}
	}
	if owners != "ABAB" {
		t.Errorf("turns %s", owners)
	}

	// An operator may opt into a shared limit.
	e.store.limits.ServerGames = e.number(`SELECT sum(games) FROM usage`) + 5
	e.want("PUT", bob+"/files/x", noise(3000), 429, "whole server")
	e.store.limits.ServerGames = 0

	// Leaving takes the data along but not the limits.
	used := e.number(`SELECT sum(games) FROM usage WHERE account = 'bob'`)
	e.want("DELETE", "/v1/account", map[string]string{"name": "Alice"}, 400)
	e.want("DELETE", "/v1/account", map[string]string{"name": "bob"}, 204)
	e.want("GET", bob, nil, 401)
	for _, table := range []string{"storages", "studies", "blocks", "jobs", "activity", "sessions"} {
		if n := e.number(`SELECT count(*) FROM ` + table + ` WHERE account = 'bob'`); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
	e.connect("Bob")
	if got := field[map[string]any](t, e.want("GET", "/v1/me", nil, 200), "usage")["games"]; got != float64(used) {
		t.Errorf("%v games used after coming back, want %d", got, used)
	}
	if err := e.store.Suspend("Bob", true); err != nil {
		t.Fatal(err)
	}
	e.want("DELETE", "/v1/account", map[string]string{"name": "Bob"}, 204)
	e.login("Bob")
	e.want("GET", "/v1/me", nil, 200, `"suspended":true`)
}

func TestSessions(t *testing.T) {
	e := start(t, hostedConfig)
	e.login("Alice")
	e.want("POST", "/v1/storages", map[string]string{"name": "x"}, 403, "notice")
	e.want("POST", "/v1/accept", nil, 204)
	if c := e.cookies["Alice"]; !strings.HasPrefix(c, "__Host-session=") {
		t.Error(c)
	}
	path, _ := e.create("A")
	post := func(header http.Header) int {
		status, _ := e.do("POST", path+"/sql", map[string]string{"sql": "SELECT 1"}, header)
		return status
	}
	for _, c := range []struct {
		header http.Header
		want   int
	}{
		{nil, 200}, {http.Header{"Origin": {"https://chess.example"}}, 200},
		{http.Header{"Origin": {"https://evil.example"}}, 403}, {http.Header{"Origin": {"null"}}, 403}, {http.Header{"Origin": {"http://chess.example"}}, 403},
		{http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403}, {http.Header{"Sec-Fetch-Site": {"same-site"}}, 403},
		{http.Header{"Cookie": {"__Host-session=wrong"}}, 401}, {http.Header{"Cookie": {""}}, 401},
	} {
		if got := post(c.header); got != c.want {
			t.Errorf("%v: %d", c.header, got)
		}
	}
	// By another name, such as the address of the machine.
	req, _ := http.NewRequest("GET", e.web.URL+"/v1/me", nil)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("%v %v", res, err)
	}
	if res, err := http.Get(e.web.URL + "/healthz"); err != nil || res.StatusCode != 200 {
		t.Errorf("%v %v", res, err)
	}
	res := e.send("GET", "/", nil, nil)
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.Header.Get("Strict-Transport-Security") == "" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Error(res.Header)
	}

	e.restart()
	e.want("GET", path+"/files", nil, 423) // still signed in, but the key is gone
	old := e.cookies["Alice"]
	e.want("POST", "/v1/logout", nil, 204)
	e.cookies["Alice"] = old
	e.want("GET", path+"/files", nil, 401)
	e.login("Alice")
	e.sleep(sessionTime + time.Second)
	e.want("GET", path+"/files", nil, 401)
	e.login("Alice")
	e.config.Allow = []string{"Bob"}
	e.restart()
	e.want("GET", path+"/files", nil, 403, "invited")

	// A sign-in that another browser started, and an old one.
	link := field[string](t, e.want("POST", "/v1/login", nil, 200), "url")
	state := link[strings.Index(link, "state=")+6:]
	e.want("GET", callbackPath+"?code=x&state="+state, nil, 400, "does not match")
	if status, _ := e.do("GET", callbackPath+"?code=x&state=y", nil, http.Header{"Cookie": {"lichess_state=y"}}); status != 400 {
		t.Error(status)
	}
}

func TestLocalModeKeepsOthersOut(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	for _, h := range []http.Header{{"Origin": {"http://evil.example"}}, {"Origin": {"http://127.0.0.1:1"}}, {"Sec-Fetch-Site": {"cross-site"}}, {"Sec-Fetch-Site": {"same-site"}}} {
		if status, _ := e.do("GET", path+"/files", nil, h); status != 403 {
			t.Errorf("%v: %d", h, status)
		}
	}
	req, _ := http.NewRequest("GET", e.web.URL+"/v1/me", nil)
	req.Host = "evil.example"
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("%v %v", res, err)
	}
	// Another account takes over the place of the first, not its data.
	e.connect("Second")
	e.want("GET", path, nil, 404)
	e.want("GET", path+"/files", nil, 423)
	if len(e.f.tokens) != 1 {
		t.Errorf("%d tokens", len(e.f.tokens))
	}
	e.want("POST", "/v1/logout", nil, 204)
	e.want("GET", "/v1/me", nil, 200, `"connected":false`)
	e.want("GET", path, nil, 409, "no Lichess account")
	e.connect("Tester")
	e.want("GET", path, nil, 200, `"open":false`)
}

func TestSpeedOfManyUsers(t *testing.T) {
	// Readers of open storages do not wait for a write that is on its way.
	e := start(t, hostedConfig)
	e.connect("Alice")
	path, _ := e.create("A")
	e.sql(path, `CREATE TABLE t (x)`)
	release, err := e.store.hold(t.Context(), "alice/"+strings.TrimPrefix(path, "/v1/storages/"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan error, 1)
	go func() {
		for i := range 20 {
			if status, out := e.do("POST", path+"/sql", map[string]string{"sql": "SELECT 1"}, nil); status != 200 {
				done <- fmt.Errorf("%d: %d %s", i, status, out)
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("reading waits for writing")
	}
}

// The first page plays what a visitor types.
func TestTry(t *testing.T) {
	e := start(t)
	text := "Chess, \u265e and 日本"
	games := field[[]gameView](t, e.want("POST", "/v1/try", []byte(text), 200), "games")
	var pgn []string
	for _, g := range games {
		pgn = append(pgn, g.PGN)
	}
	if got, err := codec.Decode(codec.Join(pgn)); err != nil || string(got) != text {
		t.Errorf("%q %v", got, err)
	}
	e.want("POST", "/v1/try", noise(maxTry), 200)
	e.want("POST", "/v1/try", noise(maxTry+1), 413)
	e.want("POST", "/v1/try", []byte{}, 400)
}

func TestPagesAreCachedByContent(t *testing.T) {
	e := start(t)
	for _, path := range []string{"/", "/docs", "/style.css"} {
		res := e.send("GET", path, nil, nil)
		res.Body.Close()
		tag := res.Header.Get("ETag")
		if res.StatusCode != 200 || tag == "" {
			t.Fatalf("%s: %d, ETag %q", path, res.StatusCode, tag)
		}
		if status, _ := e.do("GET", path, nil, http.Header{"If-None-Match": {tag}}); status != 304 {
			t.Errorf("%s: %d for a page the browser has", path, status)
		}
	}
	if status, _ := e.do("GET", "/v1/me", nil, nil); status != 200 {
		t.Error(status)
	}
}

func TestAccountAndSettings(t *testing.T) {
	e := start(t, hostedConfig)
	e.connect("Alice")
	a, _ := e.create("A")
	e.want("PUT", "/v1/settings", map[string]int{"autoLock": 30}, 204)
	e.connect("Bob")
	b, _ := e.create("B")
	for _, c := range []struct {
		body any
		want int
	}{
		{map[string]int{"autoLock": 4}, 400}, {map[string]int{"autoLock": -1}, 400}, {map[string]int{"autoLock": maxAutoLock + 1}, 400}, {map[string]int{"autoLock": 5}, 204},
		{map[string]int{"bigGames": 62}, 400}, {map[string]int{"bigGames": 1001}, 400}, {map[string]int{"bigGames": 63}, 204}, {[]byte("{"), 400},
		{map[string]int{"autoLock": 60, "bigGames": 9999}, 400},
	} {
		e.want("PUT", "/v1/settings", c.body, c.want)
	}
	// One setting leaves the other alone, and neither reaches another account.
	e.want("GET", "/v1/me", nil, 200, `"autoLock":5`, `"bigGames":63`)
	out := e.want("GET", "/v1/account", nil, 200, `/@/Bob"`, `["study:read","study:write"]`)
	if strings.Contains(out, "Alice") {
		t.Error("Bob sees Alice")
	}
	if s := field[[]sessionView](t, out, "sessions"); len(s) != 1 || !s[0].Current || s[0].Started == nil {
		t.Errorf("%+v", s)
	}
	e.user = "Alice"
	e.want("GET", "/v1/me", nil, 200, `"autoLock":30`, `"bigGames":1000`)

	// A second browser, then out of both. Bob stays signed in.
	first := e.cookies["Alice"]
	e.login("Alice")
	if s := field[[]sessionView](t, e.want("GET", "/v1/account", nil, 200), "sessions"); len(s) != 2 {
		t.Errorf("%+v", s)
	}
	e.want("DELETE", "/v1/sessions", nil, 204)
	e.want("GET", a, nil, 401)
	e.cookies["Alice"] = first
	e.want("GET", a, nil, 401)
	e.user = "Bob"
	e.want("GET", b, nil, 200, `"open":true`)
	e.user = "nobody"
	e.want("GET", "/v1/account", nil, 401)
	e.want("PUT", "/v1/settings", map[string]int{"autoLock": 0}, 401)
	e.want("DELETE", "/v1/sessions", nil, 401)
}

func TestAutoLock(t *testing.T) {
	e := linked(t)
	path, key := e.create("A")
	other, _ := e.create("B")
	api := e.apiKey(path)
	e.sleep(48 * time.Hour)
	e.work()
	e.want("GET", path+"/files", nil, 200) // never, unless asked for
	e.want("PUT", "/v1/settings", map[string]int{"autoLock": 15}, 204)
	for range 3 { // use keeps it open
		e.sleep(14 * time.Minute)
		e.want("GET", path+"/files", nil, 200)
	}
	e.want("GET", other, nil, 200) // looking at the numbers does not
	e.work()
	e.want("GET", other, nil, 200, `"open":false`)
	e.sleep(14 * time.Minute)
	e.want("GET", path, nil, 200, `"open":true`)
	e.sleep(time.Minute)
	e.call(api, "GET", "/tables", nil, 200)
	e.want("GET", path+"/files", nil, 423) // exactly on time, also when the worker is busy
	e.want("GET", "/v1/me", nil, 200, "Storage locked after 15 minutes")
	e.call(api, "GET", "/tables", nil, 200) // programs go on
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.sleep(15 * time.Minute)
	e.work()
	if n := e.loadedCount(); n != 0 {
		t.Errorf("%d keys are still in memory", n)
	}
}

func TestReadsAndSignInsAreLimited(t *testing.T) {
	e := linked(t, func(c *Config) { c.Limits.Requests = 3 })
	path, key := e.create("A")
	for i := range 4 {
		e.want("POST", path+"/lock", nil, 204)
		e.want("POST", "/v1/open", map[string]string{"key": key}, []int{200, 200, 200, 429}[i])
	}
	e.sleep(time.Minute)
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)

	calls := e.f.count("POST /api/token")
	for range maxLoginsPerMinute + 5 {
		e.login("Tester")
	}
	if n := e.f.count("POST /api/token") - calls; n != maxLoginsPerMinute {
		t.Errorf("%d sign-ins reached Lichess", n)
	}
	if n := len(e.store.turns); n != 0 {
		t.Errorf("%d locks are left over", n)
	}
}

// A browser shows nothing at all for a broken icon file, and no error.
func TestIconsAreWellFormed(t *testing.T) {
	for _, name := range []string{"web/icon.svg", "web/icons.svg", "web/pieces.svg", "web/chevron.svg"} {
		data, err := webFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for d := xml.NewDecoder(bytes.NewReader(data)); err == nil; {
			_, err = d.Token()
		}
		if err != io.EOF {
			t.Errorf("%s: %v", name, err)
		}
	}
}
