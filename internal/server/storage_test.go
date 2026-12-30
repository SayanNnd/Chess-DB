package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStorageLifecycle(t *testing.T) {
	e := linked(t)
	path, key := e.create("Recipes")
	id := strings.TrimPrefix(path, "/v1/storages/")
	e.want("POST", "/v1/storages", map[string]string{"name": "Recipes"}, 409, "already")
	e.want("POST", "/v1/storages", map[string]string{"name": " x"}, 400)
	e.sql(path, `CREATE TABLE t (id INTEGER PRIMARY KEY, x)`)
	e.want("PUT", path+"/files/notes/a.txt", []byte("hello"), 201)
	other, otherKey := e.create("Other")

	e.want("POST", path+"/lock", nil, 204)
	for _, c := range []struct{ method, path string }{{"POST", "/sql"}, {"GET", "/tables"}, {"GET", "/files"}, {"GET", "/files/notes/a.txt"},
		{"DELETE", "/files/notes/a.txt"}, {"GET", "/history"}, {"POST", "/restore"}, {"GET", "/blocks"}, {"GET", "/export"}, {"GET", "/blocks/x"}} {
		e.want(c.method, path+c.path, map[string]any{"sql": "SELECT 1", "commit": 1}, 423, "locked")
	}
	e.want("PUT", path+"/files/b", []byte("x"), 423)
	e.want("GET", "/v1/me", nil, 200, `"name":"Recipes"`, `"open":false`)

	e.want("POST", "/v1/open", map[string]string{"key": otherKey, "storage": id}, 403, "does not fit")
	e.want("POST", "/v1/open", map[string]string{"key": "nonsense"}, 400)
	e.want("POST", "/v1/open", map[string]string{"key": keyPrefix + strings.Repeat("A", 43)}, 404, "no storage")
	e.restart()
	e.want("GET", other+"/files", nil, 423)
	e.want("POST", "/v1/open", map[string]string{"key": key, "storage": id}, 200, id)
	e.want("GET", path+"/files/notes/a.txt", nil, 200, "hello")
	e.rows(path, `SELECT count(*) FROM t`, `[[0]]`)

	// Nothing on Lichess gives a name away, and the index has no key.
	all := strings.Join(e.f.ours(), "\n")
	index, _ := os.ReadFile(filepath.Join(e.config.Dir, "index.db"))
	wal, _ := os.ReadFile(filepath.Join(e.config.Dir, "index.db-wal"))
	raw, _ := parseKey(key)
	for _, secret := range []string{"Recipes", "notes", "hello", "CREATE"} {
		if strings.Contains(all, secret) {
			t.Errorf("%q is readable on Lichess", secret)
		}
	}
	for _, secret := range []string{key, strings.TrimPrefix(key, keyPrefix), string(raw), "lio_"} {
		if bytes.Contains(append(index, wal...), []byte(secret)) {
			t.Error("a secret is in the index")
		}
	}

	// Deleting works without the key, and only touches this storage.
	e.want("POST", path+"/lock", nil, 204)
	e.want("POST", "/v1/open", map[string]string{"key": otherKey}, 200)
	e.want("DELETE", path, map[string]string{"name": "recipes"}, 400)
	e.f.set(func() {
		for _, s := range e.f.studies {
			s.chapters = append(s.chapters, fakeChapter{e.f.id(), "[Event \"Mine\"]\n\n1. e4 *"})
		}
	})
	before := len(e.f.ours())
	left := before - field[int](t, e.want("DELETE", path, map[string]string{"name": "Recipes"}, 200), "games")
	e.want("POST", "/v1/open", map[string]string{"key": key}, 404)
	e.work()
	if got := len(e.f.ours()); got != left || left == 0 {
		t.Fatalf("%d games left, want %d", got, left)
	}
	mine := 0
	for _, s := range e.f.studies {
		for _, c := range s.chapters {
			if strings.Contains(c.pgn, "Mine") {
				mine++
			}
		}
	}
	if mine != len(e.f.studies) {
		t.Fatal("deleted a chapter that is not ours")
	}
	e.sql(other, `CREATE TABLE still (x)`)
	// An emptied study takes the next storage.
	studies := len(e.f.studies)
	e.create("Third")
	if len(e.f.studies) != studies {
		t.Fatal("an emptied study was not used again")
	}
}

func TestRecoveryOnNewServer(t *testing.T) {
	e := linked(t)
	path, key := e.create("A")
	_, otherKey := e.create("B")
	e.sql(path, `CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, r, at DEFAULT (datetime('now')))`)
	for range 25 {
		e.sql(path, `INSERT INTO t (r) VALUES (random()), (hex(randomblob(200)))`)
	}
	e.want("PUT", path+"/files/big", noise(9000), 201)
	e.want("PUT", path+"/files/big", noise(12000), 200)
	e.want("PUT", path+"/files/gone", []byte("x"), 201)
	e.want("DELETE", path+"/files/gone", nil, 204)
	image, history := e.image(path), e.want("GET", path+"/history", nil, 200)

	e.config.Dir = t.TempDir()
	e.restart()
	e.connect("Tester")
	e.want("GET", "/v1/me", nil, 200, `"storages":[]`)
	posts := e.f.count("POST /api/study")
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	if e.f.count("POST /api/study") != posts {
		t.Error("recovery wrote games")
	}
	if e.image(path) != image {
		t.Error("the database is not the same")
	}
	if e.want("GET", path+"/history", nil, 200) != history {
		t.Error("the history is not the same")
	}
	if e.want("GET", path+"/files/big", nil, 200) != strings.TrimSpace(string(noise(12000))) {
		t.Error("the file is not the same")
	}
	e.want("GET", path+"/files/gone", nil, 404)
	e.want("POST", "/v1/open", map[string]string{"key": otherKey}, 200)
	e.sql(path, `INSERT INTO t (r) VALUES (1)`)
	e.want("PUT", path+"/files/new", noise(9000), 201)
	e.work() // deletes what the first server had not
	e.want("POST", path+"/lock", nil, 204)
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.rows(path, `SELECT count(*) FROM t`, `[[51]]`)
	live := e.number(`SELECT count(*) FROM blocks WHERE state <> 1`)
	if live != 0 {
		t.Errorf("%d blocks are not live", live)
	}
}

func TestMissingGamesStopOpening(t *testing.T) {
	for name, c := range map[string]struct {
		harm  func(f *fakeLichess, s *fakeStudy)
		fresh bool
	}{
		"a chapter in the middle":    {func(f *fakeLichess, s *fakeStudy) { s.chapters = append(s.chapters[:8:8], s.chapters[9:]...) }, false},
		"a chapter, on a new server": {func(f *fakeLichess, s *fakeStudy) { s.chapters = append(s.chapters[:8:8], s.chapters[9:]...) }, true},
		"the newest commit":          {func(f *fakeLichess, s *fakeStudy) { s.chapters = s.chapters[:len(s.chapters)-1] }, false},
		"a changed move":             {func(f *fakeLichess, s *fakeStudy) { f.mangle = changedMove }, false},
		"the study":                  {func(f *fakeLichess, s *fakeStudy) { s.owner = "Nobody" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := linked(t)
			path, key := e.create("A")
			e.sql(path, `CREATE TABLE t (x)`)
			for range 5 {
				e.sql(path, `INSERT INTO t VALUES (random())`)
			}
			if c.fresh {
				e.config.Dir = t.TempDir()
			}
			e.restart()
			if c.fresh {
				e.connect("Tester")
			}
			e.f.set(func() {
				for _, s := range e.f.studies {
					c.harm(e.f, s)
				}
			})
			e.want("POST", "/v1/open", map[string]string{"key": key}, 502, "Lichess")
			e.want("GET", path+"/files", nil, 423)
		})
	}
}

func TestSQL(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	out := e.sql(path, `CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT, d DATE, b BLOB)`)
	if field[int](t, out, "commit") != 2 || field[int](t, out, "games") < 1 {
		t.Fatal(out)
	}
	e.sql(path, `INSERT INTO t VALUES (?, ?, ?, ?)`, int64(9007199254740993), "Zoë", "2026-01-02", map[string]string{"base64": "AP8="})
	e.rows(path, `SELECT * FROM t`, `[[9007199254740993,"Zoë","2026-01-02",{"base64":"AP8="}]]`)
	games := e.f.count("POST")
	e.rows(path, `SELECT 1`, `[[1]]`)
	e.rows(path, `UPDATE t SET name = 'x' WHERE 0; SELECT 2`, `[[2]]`)
	if e.f.count("POST") != games {
		t.Error("reading sent something to Lichess")
	}
	out = e.want("POST", path+"/sql", map[string]any{"statements": []map[string]any{
		{"sql": "INSERT INTO t (name) VALUES (?)", "params": []any{"a"}}, {"sql": "INSERT INTO t (name) VALUES (?)", "params": []any{true}},
	}}, 200)
	if field[int](t, out, "commit") != 4 {
		t.Fatal(out)
	}
	image := e.image(path)
	for _, body := range []any{
		map[string]any{"sql": "INSERT INTO nope VALUES (1)"}, map[string]any{"sql": ""}, map[string]any{"sql": "SELECT ?"},
		map[string]any{"sql": "INSERT INTO t (name) VALUES (1); INSERT INTO nope VALUES (1)"},
		map[string]any{"sql": "SELECT ?", "params": []any{[]int{1}}}, map[string]any{"sql": "SELECT ?", "params": []any{map[string]int{"a": 1}}},
		map[string]any{"sql": "ATTACH 'x' AS y"}, []byte(`{"sql": "SELECT ?", "params": [99999999999999999999]}`), []byte(`{`),
	} {
		e.want("POST", path+"/sql", body, 400)
	}
	e.want("POST", path+"/sql", map[string]any{"sql": "INSERT INTO t (b) VALUES (randomblob(100000))"}, 413, "Split it")
	if e.image(path) != image {
		t.Error("a refused request changed the database")
	}
	e.want("GET", path+"/tables", nil, 200, `"rows":3`, `"notNull":false`)
}

func TestFailedWritesChangeNothing(t *testing.T) {
	for name, c := range map[string]struct {
		harm   func(f *fakeLichess)
		status int
	}{
		"partial import": {func(f *fakeLichess) { f.acceptMax = 2 }, 502},
		"import refused": {func(f *fakeLichess) { f.fail["POST /api/study/"] = 500 }, 502},
		"rate limited":   {func(f *fakeLichess) { f.fail["POST /api/study/"] = 429 }, 503},
		"later limited":  {func(f *fakeLichess) { f.fail["POST /api/study/"], f.failAfter = 429, 1 }, 503},
		"unreadable":     {func(f *fakeLichess) { f.fail["GET /api/study/"] = 500 }, 502},
		"altered":        {func(f *fakeLichess) { f.mangle = changedMove }, 502},
		"signed out":     {func(f *fakeLichess) { f.fail["POST /api/study/"] = 401 }, 502},
		"cannot clean up": {func(f *fakeLichess) {
			f.acceptMax = 2
			f.fail["DELETE /api/study/"] = 500
		}, 502},
	} {
		t.Run(name, func(t *testing.T) {
			e := linked(t)
			path, key := e.create("A")
			e.sql(path, `CREATE TABLE t (x)`)
			e.want("PUT", path+"/files/f", noise(6000), 201)
			image := e.image(path)
			e.f.set(func() { c.harm(e.f) })
			// Both take several blocks.
			e.want("PUT", path+"/files/f", noise(12000), c.status)
			e.sleep(2 * time.Minute)
			e.want("POST", path+"/sql", map[string]any{"sql": "INSERT INTO t VALUES (hex(randomblob(6000)))"}, c.status)
			if e.image(path) != image {
				t.Error("the database changed")
			}
			if e.want("GET", path+"/files/f", nil, 200) != strings.TrimSpace(string(noise(6000))) {
				t.Error("the file changed")
			}
			e.f.set(func() { e.f.fail, e.f.acceptMax, e.f.mangle = map[string]int{}, 0, nil })
			e.sleep(2 * time.Minute)
			check := func() {
				t.Helper()
				if e.image(path) != image || e.want("GET", path+"/files/f", nil, 200) != strings.TrimSpace(string(noise(6000))) {
					t.Fatal("the storage is not as before")
				}
			}
			if name == "cannot clean up" {
				// Also with the leftovers still on Lichess.
				e.restart()
				e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
				check()
			}
			e.sql(path, `INSERT INTO t VALUES (1)`)
			image = e.image(path)
			e.work()
			if left := e.number(`SELECT coalesce(sum(games), 0) FROM blocks`); left != len(e.f.ours()) {
				t.Errorf("%d games on Lichess, %d in the index", len(e.f.ours()), left)
			}
			e.config.Dir = t.TempDir()
			e.restart()
			e.connect("Tester")
			e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
			check()
		})
	}
}

func TestLeftoversOnNewServer(t *testing.T) {
	// A failed write that could not be cleaned up, and an index that is lost.
	e := linked(t)
	path, key := e.create("A")
	e.sql(path, `CREATE TABLE t (x)`)
	e.f.set(func() { e.f.acceptMax, e.f.fail["DELETE /api/study/"] = 2, 500 })
	e.want("POST", path+"/sql", map[string]any{"sql": "INSERT INTO t VALUES (hex(randomblob(500)))"}, 502)
	e.f.set(func() { e.f.fail, e.f.acceptMax = map[string]int{}, 0 })
	e.config.Dir = t.TempDir()
	e.restart()
	e.connect("Tester")
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.want("GET", path, nil, 200, "Some games")
	e.rows(path, `SELECT count(*) FROM t`, `[[0]]`)
}

func TestConcurrentWrites(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	e.sql(path, `CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, x)`)
	var wait sync.WaitGroup
	for i := range 8 {
		wait.Go(func() {
			if status, out := e.do("POST", path+"/sql", map[string]any{"sql": fmt.Sprintf("INSERT INTO t (x) VALUES (%d)", i)}, nil); status != 200 {
				t.Errorf("%d %s", status, out)
			}
			e.do("GET", "/v1/me", nil, nil)
		})
	}
	wait.Wait()
	e.rows(path, `SELECT count(*), max(id), count(DISTINCT x) FROM t`, `[[8,8,8]]`)
}

func TestTimeTravel(t *testing.T) {
	e := linked(t)
	path, key := e.create("A")
	images := map[int]string{1: ""}
	e.sql(path, `CREATE TABLE t (x)`)
	images[2] = e.image(path)
	e.sql(path, `INSERT INTO t WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 400) SELECT hex(zeroblob(20)) FROM n`)
	images[3] = e.image(path)
	e.want("PUT", path+"/files/f", []byte("x"), 201)
	images[4] = images[3]
	e.sql(path, `DROP TABLE t; CREATE TABLE u (y)`)
	images[5] = e.image(path)
	check := func() {
		t.Helper()
		for seq, want := range images {
			if got := e.want("GET", fmt.Sprintf("%s/export?at=%d", path, seq), nil, 200); got != want {
				t.Errorf("commit %d is not the same", seq)
			}
		}
	}
	check()
	e.want("POST", path+"/sql", map[string]any{"sql": "SELECT count(*) FROM t", "at": 3}, 200, `[[400]]`)
	e.want("POST", path+"/sql", map[string]any{"sql": "DELETE FROM t", "at": 3}, 400, "read only")
	e.want("POST", path+"/sql", map[string]any{"sql": "SELECT 1", "at": 99}, 404)
	e.want("GET", path+"/tables?at=3", nil, 200, `"rows":400`)
	e.want("GET", path+"/tables?at=x", nil, 400)
	e.want("POST", path+"/restore", map[string]int{"commit": 3}, 200, `"commit":6`, `"restores":3`)
	images[6] = images[3]
	e.want("POST", path+"/restore", map[string]int{"commit": 3}, 409)
	e.want("POST", path+"/restore", map[string]int{"commit": 1}, 200)
	images[7] = ""
	e.want("POST", path+"/restore", map[string]int{"commit": 5}, 200)
	images[8] = images[5]
	check()
	e.want("GET", path+"/files/f", nil, 200, "x")
	e.config.Dir = t.TempDir()
	e.restart()
	e.connect("Tester")
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	check()
	if e.image(path) != images[5] {
		t.Error("the newest state is not the same")
	}
}

func TestFiles(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	allBytes := make([]byte, 256)
	for i := range allBytes {
		allBytes[i] = byte(i)
	}
	for name, data := range map[string][]byte{"empty": {}, "all bytes": allBytes, "docs/ünï%20 name?.txt": []byte("hi"), "docs/several-studies": noise(11000)} {
		p := path + "/files/" + strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(name, "%", "%25"), "?", "%3F"), " ", "%20")
		e.want("PUT", p, data, 201)
		res := e.send("GET", p, nil, nil)
		var got bytes.Buffer
		got.ReadFrom(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !bytes.Equal(got.Bytes(), data) {
			t.Errorf("%s: %d, %d bytes", name, res.StatusCode, got.Len())
		}
		if !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s: headers %v", name, res.Header)
		}
	}
	list := e.want("GET", path+"/files?prefix=docs/", nil, 200)
	if n := len(field[[]json.RawMessage](t, list, "files")); n != 2 {
		t.Errorf("%d files in docs/", n)
	}
	for _, bad := range []string{"a//b", "a/", "%2e%2e/b", "a/%2e/b", "a%5Cb", "a%00b", "a%0Ab", strings.Repeat("x", 513), "%ff"} {
		if status, out := e.do("PUT", path+"/files/"+bad, []byte("x"), nil); status != 400 && status != 307 {
			t.Errorf("%q: %d %s", bad, status, out)
		}
	}
	dry := e.want("PUT", path+"/files/empty?dry=1", noise(5000), 200, `"replaces":true`, `"direct":true`)
	if field[int](t, dry, "games") < 40 {
		t.Error(dry)
	}
	e.want("GET", path+"/files/empty", nil, 200)
	e.want("DELETE", path+"/files/empty", nil, 204)
	e.want("DELETE", path+"/files/empty", nil, 404)

	// Every game can be looked at.
	blocks := field[[]blockInfo](t, e.want("GET", path+"/blocks", nil, 200), "blocks")
	games := 0
	for _, b := range blocks {
		games += b.Games
	}
	e.work()
	if games != len(e.f.ours()) {
		t.Errorf("%d games listed, %d on Lichess", games, len(e.f.ours()))
	}
	e.want("GET", path+"/blocks/"+blocks[0].ID, nil, 200, `"san"`)
	e.want("GET", path+"/blocks/none", nil, 404)
}

func TestAPIKeys(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	other, _ := e.create("B")
	e.sql(other, `CREATE TABLE secret (x)`)
	e.want("PUT", other+"/files/secret", []byte("x"), 201)
	key := field[string](t, e.want("POST", path+"/apikey", nil, 201), "key")
	call := func(key, method, path string, body any, status int, contains string) {
		t.Helper()
		if got, out := e.do(method, path, body, http.Header{"Authorization": {"Bearer " + key}}); got != status || !strings.Contains(out, contains) {
			t.Fatalf("%s %s: got %d %s, want %d %s", method, path, got, out, status, contains)
		}
	}
	call(key, "POST", "/api/v1/sql", map[string]any{"sql": "CREATE TABLE t (x)"}, 200, `"commit":2`)
	call(key, "GET", "/api/v1/tables", nil, 200, `"t"`)
	call(key, "PUT", "/api/v1/files/a/b", []byte("data"), 201, "")
	call(key, "GET", "/api/v1/files/a/b", nil, 200, "data")
	call(key, "GET", "/api/v1/files", nil, 200, "a/b")
	call(key, "GET", "/api/v1/files/secret", nil, 404, "")
	call(key, "POST", "/api/v1/sql", map[string]any{"sql": "SELECT * FROM secret"}, 400, "no such table")
	call(key, "DELETE", "/api/v1/files/a/b", nil, 204, "")
	call("cdbapi_wrong", "GET", "/api/v1/files", nil, 401, "")
	e.want("GET", "/api/v1/files", nil, 401)
	e.want("GET", "/api/v1/files?key="+key, nil, 401)
	index, _ := os.ReadFile(filepath.Join(e.config.Dir, "index.db-wal"))
	if bytes.Contains(index, []byte(key)) {
		t.Error("the API key is in the index")
	}

	fresh := field[string](t, e.want("POST", path+"/apikey", nil, 201), "key")
	call(key, "GET", "/api/v1/files", nil, 401, "")
	call(fresh, "GET", "/api/v1/files", nil, 200, "")
	e.want("POST", path+"/lock", nil, 204)
	call(fresh, "GET", "/api/v1/files", nil, 423, "locked")
	e.want("DELETE", path+"/apikey", nil, 204)
	call(fresh, "GET", "/api/v1/files", nil, 401, "")

	key = field[string](t, e.want("POST", other+"/apikey", nil, 201), "key")
	e.sleep(2 * time.Minute)
	for range 60 {
		call(key, "GET", "/api/v1/files", nil, 200, "")
	}
	call(key, "GET", "/api/v1/files", nil, 429, "retryAt")
	e.sleep(time.Minute)
	call(key, "GET", "/api/v1/files", nil, 200, "")
}
