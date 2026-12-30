package server

import (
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

func (e *env) do(method, path, body string) (int, string, http.Header) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.web.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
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

func (e *env) want(method, path, body string, status int, response string) {
	e.t.Helper()
	got, out, _ := e.do(method, path, body)
	if got != status || response != "" && out != response {
		e.t.Fatalf("%s %s: got %d %q, want %d %q", method, path, got, out, status, response)
	}
}

const user = "/v1/keys/user:123"

// noise returns text that compression cannot shrink.
func noise(n int) string {
	value := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(value)
	return string(value)
}

func TestAcrossRestart(t *testing.T) {
	e := start(t, t.TempDir())
	e.want("PUT", user, `{"v":"a"}`, 201, "")
	e.want("PUT", "/v1/keys/b", `{"v":"b"}`, 201, "")
	e.stop()

	e = start(t, e.dir)
	if _, _, h := e.do("GET", user, ""); h.Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", h.Get("Content-Type"))
	}
	e.want("GET", user, "", 200, `{"v":"a"}`)
	e.want("PUT", user, `{"v":"a2"}`, 204, "")
	e.want("GET", user, "", 200, `{"v":"a2"}`)
	e.want("DELETE", user, "", 204, "")
	e.want("DELETE", user, "", 204, "")
	e.want("GET", user, "", 404, "")
	e.want("GET", "/v1/keys/b", "", 200, `{"v":"b"}`)
	e.want("GET", "/v1/keys", "", 200,
		"{\"keys\":[{\"key\":\"b\",\"contentType\":\"application/json\",\"size\":9,\"stored\":9,\"games\":1,\"store\":\"local\"}]}\n")
}

func TestRefusesOtherWebsites(t *testing.T) {
	e := start(t, t.TempDir())
	e.want("PUT", user, "mine", 201, "")
	own := strings.TrimPrefix(e.web.URL, "http://")
	_, port, _ := strings.Cut(own, ":")
	for _, c := range []struct {
		host, origin, site string
		status             int
	}{
		{own, "", "", 200},
		{own, "http://" + own, "same-origin", 200},
		{own, "", "none", 200},
		{"localhost:" + port, "http://localhost:" + port, "same-origin", 200},
		{"[::1]:" + port, "", "", 200},
		{"evil.example", "", "", 403},
		{"evil.example:" + port, "http://evil.example:" + port, "same-origin", 403},
		{"127.0.0.1.evil.example:" + port, "", "", 403},
		{"192.168.1.5:" + port, "", "", 403},
		{own, "https://evil.example", "", 403},
		{own, "null", "", 403},
		{own, "http://127.0.0.1:3000", "same-site", 403},
		{own, "", "cross-site", 403},
	} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			if c.status == 200 && method == "DELETE" {
				continue
			}
			req, _ := http.NewRequest(method, e.web.URL+user, strings.NewReader("mine"))
			req.Host = c.host
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.site != "" {
				req.Header.Set("Sec-Fetch-Site", c.site)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode/100 != c.status/100 {
				t.Errorf("%s %+v: got %d", method, c, res.StatusCode)
			}
		}
	}
	e.want("GET", user, "", 200, "mine")
	req, _ := http.NewRequest("GET", e.web.URL+"/", nil)
	req.Host = "evil.example"
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Fatalf("page served to another host name: %v %v", res, err)
	}
	for addr, want := range map[string]bool{
		"127.0.0.1:1": true, "localhost:1": true, "[::1]:1": true,
		":1": false, "0.0.0.0:1": false, "[::]:1": false, "192.168.1.5:1": false, "example.com:1": false, "127.0.0.1": false,
	} {
		if IsLoopback(addr) != want {
			t.Errorf("IsLoopback(%q) = %v", addr, !want)
		}
	}
}

func TestRejectsBadRequests(t *testing.T) {
	e := start(t, t.TempDir())
	for _, key := range []string{".", "..", "%2e%2e", "a%2Fb", "a%20b", "%C3%A9", strings.Repeat("k", 129)} {
		e.want("PUT", "/v1/keys/"+key, "x", 400, "")
	}
	e.want("PUT", "/v1/keys/"+strings.Repeat("k", 128), "x", 201, "")
	e.want("PUT", "/v1/keys/big", strings.Repeat("x", MaxValueBytes+1), 413, "")
	if status, body, _ := e.do("PUT", "/v1/keys/big", noise(MaxStoredBytes+1)); status != 413 || !strings.Contains(body, "after compression") {
		t.Fatal(status, body)
	}
	e.want("GET", "/v1/keys/big", "", 404, "")
	// A value over the stored limit fits when it compresses well.
	large := strings.Repeat("chess ", MaxValueBytes/6)
	e.want("PUT", "/v1/keys/big", large, 201, "")
	e.want("GET", "/v1/keys/big", "", 200, large)
	e.want("POST", user, "x", 405, "")
}

func TestInterruptedWriteKeepsPreviousValue(t *testing.T) {
	e := start(t, t.TempDir())
	e.want("PUT", user, "old", 201, "")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.store.Put(ctx, "user:123", "text/plain", []byte(noise(4000)), false); err == nil {
		t.Fatal("write outlived its context")
	}
	e.want("GET", user, "", 200, "old")
	files, err := os.ReadDir(filepath.Join(e.dir, "games"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%d game files left, %v", len(files), err)
	}
}

func TestDamagedGames(t *testing.T) {
	e := start(t, t.TempDir())
	value := noise(600)
	e.want("PUT", user, value, 201, "")
	e.want("GET", user, "", 200, value)
	found, err := lookup(t.Context(), e.store.db, "user:123")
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
	e.want("GET", user, "", 500, failure)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	e.want("GET", user, "", 200, value)

	if err := os.Remove(e.store.gamePath(ids[1])); err != nil {
		t.Fatal(err)
	}
	e.want("GET", user, "", 500, failure)
	e.want("GET", user+"/games/1", "", 500, failure)

	e.want("PUT", "/v1/keys/small", "one", 201, "")
	small, err := lookup(t.Context(), e.store.db, "small")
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
	e.want("GET", "/v1/keys/small", "", 500, failure)
}

func TestConcurrentWrites(t *testing.T) {
	e := start(t, t.TempDir())
	var wg sync.WaitGroup
	statuses := make([]int, 16)
	for i := range statuses {
		wg.Go(func() {
			statuses[i], _, _ = e.do("PUT", user, strings.Repeat(string(rune('a'+i)), 50))
			if status, body, _ := e.do("GET", user, ""); status != 200 || body != strings.Repeat(body[:1], 50) {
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
	e.want("PUT", user, noise(500), 201, "")
	var bits strings.Builder
	for n, games := 1, 1; n <= games; n++ {
		status, body, _ := e.do("GET", user+"/games/"+string(rune('0'+n)), "")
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
	e.want("GET", user+"/games/0", "", 404, "")
	e.want("GET", user+"/games/x", "", 400, "")
}

func TestBackupRestores(t *testing.T) {
	e := start(t, t.TempDir())
	e.want("PUT", user, "kept", 201, "")
	dest := filepath.Join(t.TempDir(), "backup")
	if err := e.store.Backup(dest); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Backup(dest); err == nil {
		t.Fatal("overwrote a backup")
	}
	start(t, dest).want("GET", user, "", 200, "kept")
}

func TestWebUI(t *testing.T) {
	e := start(t, t.TempDir())
	for _, path := range []string{"/", "/app.js", "/style.css", "/icon.svg"} {
		e.want("GET", path, "", 200, "")
	}
	e.want("GET", "/missing", "", 404, "")
}
