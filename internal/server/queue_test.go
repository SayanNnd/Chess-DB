package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestS3Signature(t *testing.T) {
	// The example "GET Bucket Lifecycle" from the AWS documentation.
	s := &s3{S3Config: S3Config{Region: "us-east-1", KeyID: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}}
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/?lifecycle=", nil)
	s.sign(req, nil, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	const want = "Signature=fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	fail    string // method that answers 503
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=id/") || !strings.HasPrefix(r.URL.Path, "/bucket/chess-db/") {
		w.WriteHeader(403)
		return
	}
	if r.Method == f.fail {
		w.WriteHeader(503)
		return
	}
	data, ok := f.objects[r.URL.Path]
	switch {
	case r.Method == "PUT":
		f.objects[r.URL.Path], _ = io.ReadAll(r.Body)
	case r.Method == "DELETE":
		delete(f.objects, r.URL.Path)
		w.WriteHeader(204)
	case !ok:
		w.WriteHeader(404)
	default:
		var from, to int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &from, &to)
		w.WriteHeader(206)
		w.Write(data[from : to+1])
	}
}

func (e *env) job() (j jobInfo) {
	e.t.Helper()
	for _, j := range field[[]jobInfo](e.t, e.want("GET", "/v1/me", nil, 200), "jobs") {
		return j
	}
	return j
}

func TestSharedAccountBudget(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	if _, err := e.store.db.Exec(`INSERT INTO usage VALUES ('alice', ?1, 1000, 0, 0), ('bob', ?1, 1000, 0, 0)`, testStart.Unix()); err != nil {
		t.Fatal(err)
	}
	left := 1000 - len(e.f.ours())
	data := noise(100_000)
	calls := e.f.count("")
	e.want("PUT", path+"/files/book?dry=1", data, 200, fmt.Sprintf(`"left":%d`, left), `"days":2`)
	e.want("PUT", path+"/files/book", data, 413, "exhaust your daily quota", "queue=1")
	if e.f.count("") != calls || e.job().ID != "" {
		t.Fatal("unconfirmed upload reached Lichess or the queue")
	}
	e.want("PUT", path+"/files/book?queue=1", data, 202)
	e.work()
	sent := e.job().Sent
	if sent <= left-blockGames || sent > left {
		t.Fatalf("sent %d games with %d available", sent, left)
	}
	e.want("PUT", path+"/files/extra", noise(10000), 429, "your account")
}

func TestBigFile(t *testing.T) {
	bucket := &fakeS3{objects: map[string][]byte{}}
	web := httptest.NewServer(bucket)
	defer web.Close()
	e := linked(t, func(c *Config) { c.S3 = S3Config{Endpoint: web.URL, Bucket: "bucket", KeyID: "id", Secret: "secret"} })
	path, key := e.create("A")
	data := noise(100 << 10)
	e.want("PUT", "/v1/settings", map[string]int{"bigGames": 400}, 204)
	want := strings.TrimSpace(string(data))
	e.want("PUT", path+"/files/movie", []byte("old one"), 201)
	dry := e.want("PUT", path+"/files/movie?dry=1", data, 200, `"direct":false`)
	total, days := field[int](t, dry, "games"), field[int](t, dry, "days")
	if total < 1000 || days != 3 {
		t.Fatal(dry)
	}
	e.want("PUT", path+"/files/movie", data, 413, "queue=1")
	bucket.fail = "PUT"
	e.want("PUT", path+"/files/movie?queue=1", data, 502, "Nothing was stored")
	bucket.fail = ""
	if e.number(`SELECT count(*) FROM jobs`) != 0 {
		t.Fatal("a failed upload left a job")
	}
	e.want("PUT", path+"/files/movie?queue=1", data, 202, `"queued"`)
	e.want("PUT", path+"/files/movie", []byte("x"), 409, "still being sent")
	e.want("PUT", path+"/files/second?queue=1", data, 409, "One at a time")
	e.want("GET", path+"/files/movie", nil, 200, "old one")
	for _, o := range bucket.objects {
		if strings.Contains(string(o), string(data[:32])) {
			t.Error("the staged copy is not encrypted")
		}
	}

	e.work()
	day1 := e.job()
	if day1.Sent > 400 || day1.Sent < 330 || day1.State != "sending" {
		t.Fatalf("%+v", day1)
	}
	e.sql(path, `CREATE TABLE t (x)`) // other writes still have room
	e.want("POST", path+"/lock", nil, 204)

	// The next day the bucket is down, then Lichess, then a restart.
	e.sleep(24*time.Hour + time.Minute)
	bucket.fail = "GET"
	e.work()
	bucket.fail = ""
	e.f.set(func() { e.f.fail["POST /api/study/"], e.f.failAfter = 429, 3 })
	e.sleep(2 * time.Minute)
	e.work()
	e.f.set(func() { e.f.fail = map[string]int{} })
	e.restart()
	e.sleep(2 * time.Minute)
	e.work()
	if j := e.job(); j.Sent <= day1.Sent || j.Problem != "" {
		t.Fatalf("%+v", j)
	}
	for range 4 {
		e.sleep(24*time.Hour + time.Minute)
		e.work()
	}
	if j := e.job(); j.State != "finishing" || j.Sent != j.Games {
		t.Fatalf("%+v", j)
	}
	if len(bucket.objects) != 1 {
		t.Fatal("the staged copy went too early")
	}
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.work()
	if len(bucket.objects) != 0 || e.job().ID != "" {
		t.Fatal("the file did not finish")
	}
	if e.want("GET", path+"/files/movie", nil, 200) != want {
		t.Error("the file is not the same")
	}
	if most := e.number(`SELECT max(s) FROM (SELECT sum(games) OVER (ORDER BY at RANGE BETWEEN 86399 PRECEDING AND CURRENT ROW) AS s FROM usage WHERE big)`); most > 400 {
		t.Errorf("%d games in 24 hours", most)
	}

	e.config.Dir = t.TempDir()
	e.restart()
	e.connect("Tester")
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	if e.want("GET", path+"/files/movie", nil, 200) != want {
		t.Error("the recovered file is not the same")
	}
}

func queued(t *testing.T) (e *env, path string, data []byte) {
	t.Helper()
	e = linked(t)
	path, _ = e.create("A")
	data = noise(20 << 10)
	e.want("PUT", path+"/files/f?queue=1", data, 202)
	return e, path, data
}

func (e *env) stepOnce() error {
	_, err := e.store.step(context.Background(), "tester")
	return err
}

func TestBigFileCrash(t *testing.T) {
	for name, undo := range map[string]string{
		// As if the server had stopped at some point after marking the block.
		"sent but not noted":  `UPDATE jobs SET sent = 1; UPDATE blocks SET state = 0 WHERE kind = 'file' AND rowid = (SELECT max(rowid) FROM blocks)`,
		"marked but not sent": ``,
	} {
		t.Run(name, func(t *testing.T) {
			e, path, data := queued(t)
			e.stepOnce()
			if undo == "" {
				e.f.set(func() { e.f.fail["POST /api/study/"] = 500 })
			}
			e.stepOnce()
			if undo != "" {
				if _, err := e.store.db.Exec(undo); err != nil {
					t.Fatal(err)
				}
			}
			e.f.set(func() { e.f.fail = map[string]int{} })
			imports := e.f.count("POST /api/study/")
			e.restart()
			e.work()
			parts := len(noise(0)) + (20<<10+1+blockBytes-2)/(blockBytes-1)
			if n := e.f.count("POST /api/study/") - imports; n != parts-map[bool]int{true: 2, false: 1}[undo != ""] {
				t.Errorf("%d more uploads for %d parts", n, parts)
			}
			if j := e.job(); j.State != "finishing" {
				t.Fatalf("%+v", j)
			}
			if e.number(`SELECT sum(games) FROM blocks`) != len(e.f.ours()) {
				t.Error("games are missing or doubled")
			}
			e.want("GET", path+"/files", nil, 423)
			_ = data
		})
	}
}

func TestBigFileWhileUploading(t *testing.T) {
	e, path, data := queued(t)
	e.stepOnce()
	res := e.send("GET", path+"/files/f", nil, nil)
	got, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(got) != string(data) || res.Header.Get("X-Chess-DB-Uploading") != "1" {
		t.Error("the waiting file cannot be read")
	}
	e.want("GET", path+"/files", nil, 200, `"uploading":{`)
	id := e.job().ID
	e.want("POST", "/v1/jobs/"+id+"/pause", nil, 204)
	imports := e.f.count("POST /api/study/")
	e.work()
	if e.f.count("POST /api/study/") != imports || e.job().State != "paused" {
		t.Error("a paused file was sent")
	}
	e.want("POST", "/v1/jobs/"+id+"/resume", nil, 204)
	e.stepOnce()
	used := e.number(`SELECT sum(games) FROM usage`)
	e.want("POST", "/v1/jobs/"+id+"/cancel", nil, 204)
	e.want("POST", "/v1/jobs/"+id+"/cancel", nil, 404)
	e.work()
	if n := e.number(`SELECT coalesce(sum(games), 0) FROM blocks WHERE kind = 'file'`); n != 0 {
		t.Errorf("%d games left", n)
	}
	if e.number(`SELECT sum(games) FROM usage`) != used {
		t.Error("cancelling gave games back")
	}
	if left, _ := os.ReadDir(filepath.Join(e.config.Dir, "staging")); len(left) != 0 {
		t.Error("the staged copy is still there")
	}
	e.want("GET", path+"/files/f", nil, 404)
}

func TestBigFileDamage(t *testing.T) {
	t.Run("staged copy", func(t *testing.T) {
		e, _, _ := queued(t)
		file := filepath.Join(e.config.Dir, "staging", e.job().ID)
		data, _ := os.ReadFile(file)
		data[100] ^= 1
		os.WriteFile(file, data, 0o600)
		e.work()
		if j := e.job(); j.State != "paused" || !strings.Contains(j.Problem, "damaged") {
			t.Fatalf("%+v", j)
		}
	})
	t.Run("sent games", func(t *testing.T) {
		e, path, data := queued(t)
		for range 6 {
			e.stepOnce()
		}
		// Someone deletes a chapter before the final check.
		e.f.set(func() {
			for _, s := range e.f.studies {
				if s.name == fileStudies {
					s.chapters = append(s.chapters[:3:3], s.chapters[4:]...)
				}
			}
		})
		e.work()
		e.sleep(25 * time.Hour)
		e.work()
		e.sleep(25 * time.Hour)
		e.work()
		if e.want("GET", path+"/files/f", nil, 200) != strings.TrimSpace(string(data)) || e.job().ID != "" {
			t.Fatalf("%+v", e.job())
		}
		e.want("GET", path+"/files", nil, 200, `"files":[{"name":"f"`)
	})
	t.Run("refused by Lichess", func(t *testing.T) {
		e, _, _ := queued(t)
		e.f.set(func() { e.f.fail["POST /api/study"] = 403 })
		for range maxFailures {
			e.work()
			e.sleep(time.Hour)
		}
		if j := e.job(); j.State != "paused" || !strings.Contains(j.Problem, "refused") {
			t.Fatalf("%+v", j)
		}
	})
}

func TestLimits(t *testing.T) {
	t.Run("file size", func(t *testing.T) {
		e := linked(t)
		path, _ := e.create("A")
		full := make([]byte, MaxFileBytes)
		e.want("PUT", path+"/files/full", full, 201)
		e.want("PUT", path+"/files/over", append(full, 0), 413, "1048576")
		// Without a Content-Length, and cut off.
		req, _ := http.NewRequest("PUT", e.web.URL+path+"/files/over", io.MultiReader(strings.NewReader(string(full)), strings.NewReader("x")))
		res, err := http.DefaultClient.Do(req)
		if err != nil || res.StatusCode != 413 {
			t.Errorf("%v %v", res, err)
		}
		e.want("GET", path+"/files/over", nil, 404)
	})
	t.Run("account size", func(t *testing.T) {
		e := linked(t)
		path, _ := e.create("A")
		used := e.number(`SELECT db_bytes + log_bytes + file_bytes FROM storages`)
		e.store.limits.AccountBytes = int64(used + 5000)
		e.want("PUT", path+"/files/over", make([]byte, 5001), 413, "5000 free")
		e.want("PUT", path+"/files/over?dry=1", make([]byte, 5001), 413)
		e.want("PUT", path+"/files/exact", make([]byte, 5000), 201)
		e.want("PUT", path+"/files/exact", make([]byte, 4000), 200) // smaller, so it fits
		e.want("POST", path+"/sql", map[string]any{"sql": "CREATE TABLE t (x)"}, 413, "Delete files")
		e.want("POST", path+"/sql", map[string]any{"sql": "SELECT 1"}, 200)
		e.want("GET", path+"/files/exact", nil, 200)
		e.want("DELETE", path+"/files/exact", nil, 204)

		// Two at once: only one fits.
		used = e.number(`SELECT db_bytes + log_bytes + file_bytes FROM storages`)
		e.store.limits.AccountBytes = int64(used + 5000)
		var wait sync.WaitGroup
		var mu sync.Mutex
		stored := 0
		for i := range 4 {
			wait.Go(func() {
				if status, _ := e.do("PUT", fmt.Sprintf("%s/files/%d", path, i), make([]byte, 4000), nil); status == 201 {
					mu.Lock()
					stored++
					mu.Unlock()
				}
			})
		}
		wait.Wait()
		if stored != 1 {
			t.Errorf("%d files stored", stored)
		}
	})
	t.Run("waiting files count", func(t *testing.T) {
		e, path, _ := queued(t)
		used := e.number(`SELECT db_bytes + log_bytes + file_bytes FROM storages`) + 20<<10
		e.store.limits.AccountBytes = int64(used + 100)
		e.want("PUT", path+"/files/g", make([]byte, 101), 413)
		e.want("POST", "/v1/jobs/"+e.job().ID+"/cancel", nil, 204)
		e.want("PUT", path+"/files/g", make([]byte, 101), 201)
	})
	t.Run("database growth", func(t *testing.T) {
		e := linked(t, func(c *Config) { c.Limits.AccountBytes = 60 << 10 })
		path, key := e.create("A")
		e.sql(path, `CREATE TABLE t (x)`)
		n := 0
		for ; n < 100; n++ {
			if status, _ := e.do("POST", path+"/sql", map[string]any{"sql": "INSERT INTO t VALUES (hex(randomblob(1000)))"}, nil); status == 413 {
				break
			}
		}
		if n == 0 || n == 100 {
			t.Fatalf("stopped after %d", n)
		}
		e.rows(path, `SELECT count(*) FROM t; PRAGMA integrity_check`, `[["ok"]]`)
		e.want("POST", path+"/lock", nil, 204)
		e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
		e.rows(path, `SELECT count(*) FROM t`, fmt.Sprintf(`[[%d]]`, n))
	})
	t.Run("daily games", func(t *testing.T) {
		e := linked(t, func(c *Config) { c.Limits.UserGames = 500 })
		path, _ := e.create("A")
		e.want("PUT", path+"/files/1", noise(14000), 201)
		e.want("PUT", path+"/files/2", noise(14000), 201)
		e.want("PUT", path+"/files/3", noise(14000), 201)
		out := e.want("PUT", path+"/files/4", noise(14000), 429, "left today", "retryAt")
		if at := field[time.Time](t, out, "retryAt"); !at.Equal(testStart.Add(24 * time.Hour)) {
			t.Errorf("room at %v", at)
		}
		e.want("GET", path+"/files/4", nil, 404)
		// Deleting does not reset the count.
		e.want("DELETE", path+"/files/1", nil, 204)
		e.work()
		e.want("PUT", path+"/files/4", noise(14000), 429)
		e.sleep(24*time.Hour + time.Second)
		e.want("PUT", path+"/files/4", noise(14000), 201)
	})
	t.Run("storages", func(t *testing.T) {
		e := linked(t)
		var paths []string
		for i := range 3 {
			p, _ := e.create(fmt.Sprint(i))
			paths = append(paths, p)
		}
		e.want("POST", "/v1/storages", map[string]string{"name": "x"}, 409, "open already")
		for _, p := range paths {
			e.want("POST", p+"/lock", nil, 204)
		}
		e.create("3")
		e.create("4")
		e.want("POST", "/v1/storages", map[string]string{"name": "x"}, 409, "can have 5")
	})
	t.Run("operator", func(t *testing.T) {
		e, path, _ := queued(t)
		admin, err := OpenIndex(e.config.Dir)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		calls := len(e.f.calls)
		if err := admin.Pause(true); err != nil {
			t.Fatal(err)
		}
		e.want("POST", path+"/sql", map[string]any{"sql": "CREATE TABLE t (x)"}, 503, "paused")
		e.work()
		if len(e.f.calls) != calls {
			t.Error("a paused server called Lichess")
		}
		e.want("GET", "/v1/me", nil, 200, `"paused":true`)
		admin.Pause(false)
		e.sleep(2 * time.Minute)
		e.sql(path, `CREATE TABLE t (x)`)
		if err := admin.Suspend("TESTER", true); err != nil {
			t.Fatal(err)
		}
		imports := e.f.count("POST")
		e.want("POST", path+"/sql", map[string]any{"sql": "DELETE FROM t"}, 200) // changes nothing
		e.want("POST", path+"/sql", map[string]any{"sql": "INSERT INTO t VALUES (1)"}, 403, "suspended")
		e.want("PUT", path+"/files/x", []byte("x"), 403)
		e.want("POST", path+"/restore", map[string]int{"commit": 1}, 403)
		e.want("POST", "/v1/storages", map[string]string{"name": "x"}, 403)
		e.want("GET", path+"/export", nil, 200)
		e.want("GET", path+"/files/f", nil, 200)
		e.work()
		if e.f.count("POST") != imports {
			t.Error("a suspended account wrote")
		}
		if err := admin.Suspend("nobody", true); err == nil {
			t.Error("suspended nobody")
		}
		admin.Suspend("tester", false)
		e.sql(path, `INSERT INTO t VALUES (1)`)
		if lines, err := admin.Users(); err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "Tester: ") {
			t.Errorf("%v %v", lines, err)
		}
	})
	t.Run("big file share", func(t *testing.T) {
		e, _, _ := queued(t)
		e.want("PUT", "/v1/settings", map[string]int{"bigGames": 5}, 400)
		e.want("PUT", "/v1/settings", map[string]int{"bigGames": 1001}, 400)
		e.want("PUT", "/v1/settings", map[string]int{"bigGames": 1000}, 204)
		e.want("PUT", "/v1/settings", map[string]int{"bigGames": 70}, 204)
		e.work()
		if sent := e.job().Sent; sent == 0 || sent > 70 {
			t.Errorf("%d games sent", sent)
		}
	})
}

func TestBackup(t *testing.T) {
	e, path, data := queued(t)
	e.sql(path, `CREATE TABLE t (x)`)
	admin, err := OpenIndex(e.config.Dir)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "copy")
	if err := admin.Backup(dest); err != nil {
		t.Fatal(err)
	}
	admin.Close()
	copied, _ := os.ReadFile(filepath.Join(dest, "index.db"))
	var sealed []byte
	e.store.db.QueryRow(`SELECT token FROM accounts`).Scan(&sealed)
	if len(sealed) == 0 || strings.Contains(string(copied), string(sealed)) {
		t.Error("the backup holds the Lichess token")
	}
	keys := e.want("GET", "/v1/me", nil, 200)
	e.config.Dir = dest
	e.restart()
	e.want("GET", "/v1/me", nil, 200, `"connected":false`)
	e.connect("Tester")
	if got := field[json.RawMessage](t, e.want("GET", "/v1/me", nil, 200), "jobs"); string(got) != string(field[json.RawMessage](t, keys, "jobs")) {
		t.Errorf("jobs %s", got)
	}
	e.work()
	if e.job().State != "finishing" {
		t.Errorf("%+v", e.job())
	}
	_ = data
}
