package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

type env struct {
	t     *testing.T
	dir   string
	store *Store
	web   *httptest.Server
}

func start(t *testing.T, dir string) *env {
	t.Helper()
	store, err := Open(dir, "https://lichess.invalid")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t, dir, store, httptest.NewServer(NewHandler(store))}
	t.Cleanup(e.stop)
	return e
}

func (e *env) stop() { e.web.Close(); e.store.Close() }

func (e *env) token(project string) string {
	e.t.Helper()
	token, err := e.store.IssueToken(project)
	if err != nil {
		e.t.Fatal(err)
	}
	return token
}

func (e *env) do(token, method, path, body string) (int, string, http.Header) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.web.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == "PUT" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return res.StatusCode, string(out), res.Header
}

func (e *env) want(token, method, path, body string, status int, response string) {
	e.t.Helper()
	got, out, _ := e.do(token, method, path, body)
	if got != status || response != "" && out != response {
		e.t.Fatalf("%s %s: got %d %q, want %d %q", method, path, got, out, status, response)
	}
}

const user = "/v1/keys/user:123"

func TestTwoProjectsAcrossRestart(t *testing.T) {
	e := start(t, t.TempDir())
	a, b := e.token("a"), e.token("b")
	e.want(a, "PUT", user, `{"v":"a"}`, 201, "")
	e.want(b, "PUT", user, `{"v":"b"}`, 201, "")
	e.stop()

	e = start(t, e.dir)
	if _, _, h := e.do(a, "GET", user, ""); h.Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", h.Get("Content-Type"))
	}
	e.want(a, "GET", user, "", 200, `{"v":"a"}`)
	e.want(b, "GET", user, "", 200, `{"v":"b"}`)
	e.want(a, "PUT", user, `{"v":"a2"}`, 204, "")
	e.want(a, "GET", user, "", 200, `{"v":"a2"}`)
	e.want(b, "GET", user, "", 200, `{"v":"b"}`)
	e.want(a, "DELETE", user, "", 204, "")
	e.want(a, "DELETE", user, "", 204, "")
	e.want(a, "GET", user, "", 404, "")
	e.want(b, "GET", user, "", 200, `{"v":"b"}`)
	e.want(a, "GET", "/v1/keys", "", 200, "{\"keys\":[]}\n")
	e.want(b, "GET", "/v1/keys", "", 200,
		"{\"keys\":[{\"key\":\"user:123\",\"contentType\":\"application/json\",\"size\":9,\"games\":1,\"store\":\"local\"}]}\n")
}

func TestTokens(t *testing.T) {
	e := start(t, t.TempDir())
	old := e.token("a")
	e.want(old, "PUT", user, "1", 201, "")
	fresh := e.token("a")
	for _, bad := range []string{"", "nope", old} {
		e.want(bad, "GET", user, "", 401, "")
		e.want(bad, "PUT", user, "2", 401, "")
	}
	e.want(fresh, "GET", user, "", 200, "1")
	if err := e.store.RevokeToken("a"); err != nil {
		t.Fatal(err)
	}
	e.want(fresh, "GET", user, "", 401, "")
	e.want("", "GET", user, "", 401, "")
	if err := e.store.RevokeToken("unknown"); err == nil {
		t.Fatal("revoked an unknown project")
	}
	for _, name := range []string{"index.db", "index.db-wal"} {
		if b, _ := os.ReadFile(filepath.Join(e.dir, name)); bytes.Contains(b, []byte(fresh)) {
			t.Fatalf("%s holds the token itself", name)
		}
	}
}

func TestRejectsBadRequests(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	for _, key := range []string{".", "..", "%2e%2e", "a%2Fb", "a%20b", "%C3%A9", strings.Repeat("k", 129)} {
		e.want(token, "PUT", "/v1/keys/"+key, "x", 400, "")
	}
	e.want(token, "PUT", "/v1/keys/"+strings.Repeat("k", 128), "x", 201, "")
	e.want(token, "PUT", "/v1/keys/big", strings.Repeat("x", MaxValueBytes+1), 413, "")
	e.want(token, "GET", "/v1/keys/big", "", 404, "")
	e.want(token, "POST", user, "x", 405, "")
}

func TestInterruptedWriteKeepsPreviousValue(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	e.want(token, "PUT", user, "old", 201, "")
	id, err := e.store.Authenticate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.store.Put(ctx, id, "user:123", "text/plain", make([]byte, 4000), false); err == nil {
		t.Fatal("write outlived its context")
	}
	e.want(token, "GET", user, "", 200, "old")
	files, err := os.ReadDir(filepath.Join(e.dir, "games"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%d game files left, %v", len(files), err)
	}
}

func TestDamagedGames(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	value := make([]byte, 600)
	rand.New(rand.NewSource(1)).Read(value)
	e.want(token, "PUT", user, string(value), 201, "")
	e.want(token, "GET", user, "", 200, string(value))
	id, _ := e.store.Authenticate(t.Context(), token)
	found, err := lookup(t.Context(), e.store.db, id, "user:123")
	ids := found.ids
	if err != nil || len(ids) < 2 {
		t.Fatalf("%d games, %v", len(ids), err)
	}
	const failure = "{\"error\":\"stored games are missing or corrupt\"}\n"

	// Valid games holding another value pass the codec but not the digest.
	path := e.store.gamePath(ids[0])
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("1. e4 *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.want(token, "GET", user, "", 500, failure)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	e.want(token, "GET", user, "", 200, string(value))

	if err := os.Remove(e.store.gamePath(ids[1])); err != nil {
		t.Fatal(err)
	}
	e.want(token, "GET", user, "", 500, failure)
	e.want(token, "GET", user+"/games/1", "", 500, failure)

	e.want(token, "PUT", "/v1/keys/small", "one", 201, "")
	small, err := lookup(t.Context(), e.store.db, id, "small")
	if err != nil {
		t.Fatal(err)
	}
	other, err := codec.Encode([]byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.store.gamePath(small.ids[0]), []byte(other[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	e.want(token, "GET", "/v1/keys/small", "", 500, failure)
}

func TestConcurrentWrites(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	var wg sync.WaitGroup
	statuses := make([]int, 16)
	for i := range statuses {
		wg.Go(func() {
			statuses[i], _, _ = e.do(token, "PUT", user, strings.Repeat(string(rune('a'+i)), 50))
			if status, body, _ := e.do(token, "GET", user, ""); status != 200 || body != strings.Repeat(body[:1], 50) {
				t.Errorf("read %d %q", status, body)
			}
		})
	}
	wg.Wait()
	created := 0
	for _, s := range statuses {
		if s == 201 {
			created++
		} else if s != 204 {
			t.Errorf("status %d", s)
		}
	}
	if created != 1 {
		t.Errorf("%d writes reported creation", created)
	}
}

func TestGameTrace(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	e.want(token, "PUT", user, strings.Repeat("chess", 100), 201, "")
	var bits strings.Builder
	for n, games := 1, 1; n <= games; n++ {
		status, body, _ := e.do(token, "GET", user+"/games/"+string(rune('0'+n)), "")
		var g struct {
			Games, BitOffset int
			PGN              string
			Moves            []codec.Move
		}
		if err := json.Unmarshal([]byte(body), &g); status != 200 || err != nil {
			t.Fatal(status, err)
		}
		if g.BitOffset != bits.Len() || !strings.Contains(g.PGN, g.Moves[0].SAN) {
			t.Fatalf("game %d: offset %d, want %d", n, g.BitOffset, bits.Len())
		}
		games = g.Games
		for _, m := range g.Moves {
			bits.WriteString(m.Bits)
		}
	}
	// "CDB1", then the 500-byte length.
	if want := "01000011010001000100001000110001" + strings.Repeat("0", 55) + "111110100"; !strings.HasPrefix(bits.String(), want) {
		t.Fatalf("stream starts %s", bits.String()[:96])
	}
	e.want(token, "GET", user+"/games/0", "", 404, "")
	e.want(token, "GET", user+"/games/x", "", 400, "")
}

func TestBackupRestores(t *testing.T) {
	e := start(t, t.TempDir())
	token := e.token("a")
	e.want(token, "PUT", user, "kept", 201, "")
	dest := filepath.Join(t.TempDir(), "backup")
	if err := e.store.Backup(dest); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Backup(dest); err == nil {
		t.Fatal("overwrote a backup")
	}
	start(t, dest).want(token, "GET", user, "", 200, "kept")
}

func TestWebUI(t *testing.T) {
	e := start(t, t.TempDir())
	for _, path := range []string{"/", "/app.js", "/style.css", "/icon.svg"} {
		e.want("", "GET", path, "", 200, "")
	}
	e.want("", "GET", "/missing", "", 404, "")
}
