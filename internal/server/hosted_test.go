package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func hostedConfig(c *Config) {
	c.PublicURL, c.Secret, c.Allow = "https://chess.example", testSecret, []string{"Alice", "Bob"}
}

func TestHostedRefusesToStart(t *testing.T) {
	good := Config{Dir: t.TempDir(), LichessURL: "https://lichess.invalid", Limits: DefaultLimits}
	hostedConfig(&good)
	for name, change := range map[string]func(*Config){
		"plain http":     func(c *Config) { c.PublicURL = "http://chess.example" },
		"a path":         func(c *Config) { c.PublicURL = "https://chess.example/app" },
		"no secret":      func(c *Config) { c.Secret = "" },
		"a short secret": func(c *Config) { c.Secret = "short" },
		"no allowlist":   func(c *Config) { c.Allow = nil },
		"half of S3":     func(c *Config) { c.S3 = S3Config{Endpoint: "https://s3.example"} },
		"S3 over http":   func(c *Config) { c.S3 = S3Config{"http://s3.example", "", "b", "i", "s"} },
		"no limits":      func(c *Config) { c.Limits = Limits{} },
		"over Lichess":   func(c *Config) { c.Limits.UserGames = 1001 },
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

	// The whole server has a limit too.
	e.store.limits.ServerGames = e.number(`SELECT sum(games) FROM usage`) + 5
	e.want("PUT", bob+"/files/x", noise(3000), 429, "whole server")
	e.store.limits.ServerGames = 2000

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

// The first page shows a real game. UPDATE_SAMPLE=1 writes it again.
func TestSampleGame(t *testing.T) {
	traces, err := codec.Trace(strings.Join(codec.Encode([]byte("Hello from Chess-DB")), "\n\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	showGames(w, traces)
	if os.Getenv("UPDATE_SAMPLE") != "" {
		os.WriteFile("web/sample.json", w.Body.Bytes(), 0o644)
	}
	if got, _ := os.ReadFile("web/sample.json"); string(got) != w.Body.String() {
		t.Error("web/sample.json is not what the codec makes")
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
