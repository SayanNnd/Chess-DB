package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func (e *env) apiKey(path string) string {
	e.t.Helper()
	return field[string](e.t, e.want("POST", path+"/apikey", nil, 201), "key")
}

// call makes a request like a program.
func (e *env) call(key, method, path string, body any, status int, contains ...string) string {
	e.t.Helper()
	got, out := e.do(method, "/api/v1"+path, body, http.Header{"Authorization": {"Bearer " + key}})
	if got != status {
		e.t.Fatalf("%s %s: got %d %.300s, want %d", method, path, got, out, status)
	}
	for _, c := range contains {
		if !strings.Contains(out, c) {
			e.t.Fatalf("%s %s: got %.300s, want %q", method, path, out, c)
		}
	}
	return out
}

func (e *env) loadedCount() int {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	return len(e.store.open)
}

func query(text string) map[string]any { return map[string]any{"sql": text} }

func TestAPIWorksWithoutOpening(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	e := linked(t)
	path, storageKey := e.create("A")
	other, _ := e.create("B")
	e.sql(path, `CREATE TABLE t (x)`)
	e.want("PUT", path+"/files/f", []byte("data"), 201)
	key, otherKey := e.apiKey(path), e.apiKey(other)

	// Locked in the dashboard, then after a restart. Neither opens the dashboard.
	e.want("POST", path+"/lock", nil, 204)
	e.call(key, "POST", "/sql", query(`INSERT INTO t VALUES (1)`), 200, `"commit":4`)
	e.want("GET", path+"/files", nil, 423, `"code":"locked"`)
	e.restart()
	e.call(key, "POST", "/sql", query(`INSERT INTO t VALUES (2)`), 200, `"commit":5`)
	e.call(key, "GET", "/files/f", nil, 200, "data")
	e.want("GET", path+"/files", nil, 423)
	e.want("GET", path, nil, 200, `"open":false`)
	e.want("POST", path+"/apikey", nil, 423)
	reads := e.f.count("GET")
	e.call(key, "POST", "/sql", query(`SELECT count(*) FROM t`), 200, `[[2]]`)
	if e.f.count("GET") != reads {
		t.Error("a second request read the storage again")
	}
	// Opening it in the dashboard meets the same state, and locking leaves it to programs.
	e.want("POST", "/v1/open", map[string]string{"key": storageKey}, 200)
	e.rows(path, `SELECT count(*) FROM t`, `[[2]]`)
	e.want("POST", path+"/lock", nil, 204)
	e.call(key, "GET", "/tables", nil, 200, `"t"`)
	if e.f.count("GET") != reads {
		t.Error("opening read the storage again")
	}

	// Without use, nothing stays in memory. The next request reads it again.
	e.sleep(loadedTime)
	e.work()
	if n := e.loadedCount(); n != 0 {
		t.Errorf("%d storages in memory", n)
	}
	e.call(key, "GET", "/tables", nil, 200, `"t"`)

	// A replaced key stops, the new one goes on, also after a restart.
	e.want("POST", "/v1/open", map[string]string{"key": storageKey}, 200)
	fresh := e.apiKey(path)
	e.call(key, "GET", "/tables", nil, 401, `"code":"invalid_api_key"`)
	e.restart()
	e.call(key, "GET", "/tables", nil, 401)
	e.call(fresh, "GET", "/tables", nil, 200, `"t"`)
	e.want("DELETE", path+"/apikey", nil, 204)
	e.call(fresh, "GET", "/tables", nil, 401)
	if n := e.loadedCount(); n != 0 {
		t.Errorf("%d storages in memory after revoking", n)
	}
	if e.number(`SELECT count(*) FROM storages WHERE name = 'A' AND (api_box IS NOT NULL OR api_hash IS NOT NULL)`) != 0 {
		t.Error("something of the revoked key is left")
	}

	// A sealed storage key does not work for another storage.
	e.call(otherKey, "GET", "/files/f", nil, 404)
	e.want("POST", "/v1/open", map[string]string{"key": storageKey}, 200)
	key = e.apiKey(path)
	if _, err := e.store.db.Exec(`UPDATE storages SET api_box = (SELECT api_box FROM storages WHERE name = 'A')`); err != nil {
		t.Fatal(err)
	}
	e.restart()
	e.call(otherKey, "GET", "/tables", nil, 401)
	e.call(key, "GET", "/tables", nil, 200)

	// No key is on disk or in the log.
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(storageKey, keyPrefix))
	secrets := []string{string(raw), storageKey[len(keyPrefix):], key[len("cdbapi_"):], fresh[len("cdbapi_"):]}
	seen := 0
	filepath.WalkDir(e.config.Dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(name)
			seen += len(data)
			for _, s := range secrets {
				if strings.Contains(string(data), s) {
					t.Errorf("a key is in %s", name)
				}
			}
		}
		return err
	})
	for _, s := range secrets {
		if strings.Contains(logged.String(), s) {
			t.Error("a key is in the log")
		}
	}
	if seen < 10_000 {
		t.Errorf("looked at %d bytes only", seen)
	}
}

func TestAPIFailures(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	key := e.apiKey(path)
	e.restart()
	e.f.set(func() { e.f.fail["GET /api/study"] = 429 })
	e.call(key, "GET", "/tables", nil, 503, `"code":"lichess_busy"`, "retryAt")
	e.f.set(func() { clear(e.f.fail) })
	e.sleep(2 * time.Minute)
	e.store.Pause(true)
	e.call(key, "GET", "/tables", nil, 503, `"code":"paused"`, "retryAt")
	e.store.Pause(false)
	e.f.set(func() { e.f.fail["GET /api/study"] = 500 })
	e.call(key, "GET", "/tables", nil, 502, `"code":"lichess_failed"`)
	e.f.set(func() { clear(e.f.fail) })
	e.store.Suspend("Tester", true)
	e.call(key, "GET", "/tables", nil, 200)
	e.call(key, "POST", "/sql", query(`CREATE TABLE t (x)`), 403, `"code":"suspended"`)
	e.store.Suspend("Tester", false)
	e.want("POST", "/v1/logout", nil, 204) // disconnects, in local mode
	e.call(key, "GET", "/tables", nil, 409, `"code":"lichess_not_connected"`)
	e.connect("Tester")
	e.call(key, "GET", "/tables", nil, 200)
}

func TestSlowAndConcurrentLoads(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	e.sql(path, `CREATE TABLE t (x)`)
	key := e.apiKey(path)
	e.restart()
	e.store.loadWait = 50 * time.Millisecond
	before := e.f.count("GET /api/study/by")
	e.f.mu.Lock() // Lichess does not answer
	res := e.send("GET", "/api/v1/tables", nil, http.Header{"Authorization": {"Bearer " + key}})
	res.Body.Close()
	if res.StatusCode != 503 || res.Header.Get("Retry-After") == "" {
		t.Errorf("%d %v", res.StatusCode, res.Header)
	}
	e.store.loadWait = time.Minute
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			if status, out := e.do("GET", "/api/v1/tables", nil, http.Header{"Authorization": {"Bearer " + key}}); status != 200 || !strings.Contains(out, `"t"`) {
				t.Errorf("%d %s", status, out)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	e.f.mu.Unlock()
	group.Wait()
	if n := e.f.count("GET /api/study/by") - before; n != 1 {
		t.Errorf("read %d times", n)
	}

	// Revoked while it is being read.
	e.restart()
	e.f.mu.Lock()
	group.Go(func() {
		if status, _ := e.do("GET", "/api/v1/tables", nil, http.Header{"Authorization": {"Bearer " + key}}); status != 401 {
			t.Errorf("a revoked key got %d", status)
		}
	})
	time.Sleep(50 * time.Millisecond)
	e.want("DELETE", path+"/apikey", nil, 204)
	e.f.mu.Unlock()
	group.Wait()
	if n := e.loadedCount(); n != 0 {
		t.Errorf("%d storages in memory", n)
	}
}

func TestEviction(t *testing.T) {
	e := linked(t, func(c *Config) { c.Limits.Storages = 30 })
	keys := []string{}
	var first string
	for i := range maxLoaded + 3 {
		path, _ := e.create(fmt.Sprint("S", i))
		if i == 0 {
			first = path
		}
		e.sql(path, fmt.Sprintf(`CREATE TABLE t%d (x)`, i))
		keys = append(keys, e.apiKey(path))
		e.want("POST", path+"/lock", nil, 204)
		e.sleep(day)
	}

	// The first storage writes while more are read than fit in memory.
	e.call(keys[0], "GET", "/tables", nil, 200)
	e.f.mu.Lock()
	var group sync.WaitGroup
	group.Go(func() {
		if status, out := e.do("POST", "/api/v1/sql", query(`INSERT INTO t0 VALUES (1)`), http.Header{"Authorization": {"Bearer " + keys[0]}}); status != 200 {
			t.Errorf("%d %s", status, out)
		}
	})
	time.Sleep(50 * time.Millisecond)
	st, _ := e.store.loaded("tester", strings.TrimPrefix(first, "/v1/storages/"))
	e.sleep(loadedTime)
	e.store.sweep()
	if now, _ := e.store.loaded("tester", st.id); now != st {
		t.Error("removed a storage in use")
	}
	e.f.mu.Unlock()
	group.Wait()
	e.sleep(time.Minute)
	for i, key := range keys[1:] {
		e.call(key, "GET", "/tables", nil, 200, fmt.Sprintf(`"t%d"`, i+1))
		e.sleep(time.Second)
	}
	if n := e.loadedCount(); n > maxLoaded {
		t.Errorf("%d storages in memory", n)
	}
	e.call(keys[0], "POST", "/sql", query(`SELECT * FROM t0`), 200, `[[1]]`)
}

// Keys from before api_box have only a hash.
func TestOldAPIKey(t *testing.T) {
	e := linked(t)
	path, storageKey := e.create("A")
	key := "cdbapi_" + randomString()
	if _, err := e.store.db.Exec(`UPDATE storages SET api_hash = ?`, hash(key)); err != nil {
		t.Fatal(err)
	}
	e.want("GET", path, nil, 200, `"oldApiKey":true`)
	e.restart()
	e.call(key, "GET", "/tables", nil, 409, `"code":"api_key_outdated"`)
	e.want("POST", "/v1/open", map[string]string{"key": storageKey}, 200)
	e.call(key, "GET", "/tables", nil, 200)
	e.want("GET", path, nil, 200, `"oldApiKey":false`)
	e.restart()
	e.call(key, "GET", "/tables", nil, 200)
}

// A big file that a program queued is finished without the dashboard.
func TestBigFileFromAProgram(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	key := e.apiKey(path)
	e.restart()
	data := noise(20 << 10)
	e.call(key, "PUT", "/files/big?queue=1", data, 202)
	e.restart()
	e.work()
	if s := e.job().State; s != "finishing" {
		t.Fatal(s)
	}
	e.call(key, "GET", "/files", nil, 200, "uploading") // brings the key
	e.work()
	if n := e.number(`SELECT count(*) FROM jobs`); n != 0 {
		t.Error("the file is not finished")
	}
	if e.call(key, "GET", "/files/big", nil, 200) != string(data) {
		t.Error("the file came back different")
	}
}
