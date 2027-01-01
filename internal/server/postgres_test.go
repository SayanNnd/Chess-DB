package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func postgresTestURL(t *testing.T) (*url.URL, *sql.DB) {
	t.Helper()
	raw := os.Getenv("CHESSDB_TEST_POSTGRES")
	if raw == "" {
		t.Skip("set CHESSDB_TEST_POSTGRES to a disposable local PostgreSQL database")
	}
	u, err := url.Parse(raw)
	if err != nil || !isLoopbackHost(u.Hostname()) {
		t.Fatal("PostgreSQL integration tests require a loopback URL")
	}
	db, err := connectIndex("", raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return u, db
}

func isolatedIndex(t *testing.T, base *url.URL, db *sql.DB) string {
	t.Helper()
	name := fmt.Sprintf("chessdb_test_%d", time.Now().UnixNano())
	if _, err := db.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u := *base
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestPostgresHostedIndex(t *testing.T) {
	base, db := postgresTestURL(t)
	primary := isolatedIndex(t, base, db)
	restored := isolatedIndex(t, base, db)
	bucket := &fakeS3{objects: map[string][]byte{}}
	web := httptest.NewServer(bucket)
	t.Cleanup(web.Close)
	staging := S3Config{Endpoint: web.URL, Region: "ap-southeast-1", Bucket: "bucket", KeyID: "id", Secret: "secret"}
	e := start(t, func(c *Config) {
		hostedConfig(c)
		c.Allow = nil
		c.DatabaseURL, c.S3 = primary, staging
		c.ProxyHost = "chess-db.onrender.com"
	})
	if other, err := Open(e.config); err == nil {
		other.Close()
		t.Fatal("two servers opened one PostgreSQL index")
	}
	e.connect("Alice")
	path, key := e.create("Neon")
	e.sql(path, `CREATE TABLE sample (x); INSERT INTO sample VALUES (42)`)
	apiKey := e.apiKey(path)
	auth := http.Header{"Authorization": {"Bearer " + apiKey}}
	if status, body := e.do("GET", "/api/v1/tables", nil, auth); status != 200 {
		t.Fatalf("API key: %d %s", status, body)
	}
	e.want("PUT", "/v1/settings", map[string]int{"autoLock": 15}, 204)
	e.want("PUT", path+"/files/queued?queue=1", noise(20<<10), 202)
	job := e.job()
	e.want("GET", "/v1/me", nil, 200, "Alice")
	if _, err := os.Stat(filepath.Join(e.config.Dir, "index.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hosted mode wrote a local index: %v", err)
	}
	e.restart()
	if j := e.job(); j.ID != job.ID {
		t.Fatal("session or queue did not survive restart")
	}
	if status, body := e.do("GET", "/api/v1/tables", nil, auth); status != 200 {
		t.Fatalf("API key after restart: %d %s", status, body)
	}
	archive := filepath.Join(t.TempDir(), "backup")
	if err := e.store.Backup(archive); err != nil {
		t.Fatal(err)
	}
	local, err := OpenIndex(archive)
	if err != nil {
		t.Fatal(err)
	}
	var clean bool
	err = local.db.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM sessions) AND NOT EXISTS (SELECT 1 FROM accounts WHERE token IS NOT NULL)`).Scan(&clean)
	local.Close()
	if err != nil || !clean {
		t.Fatalf("backup contains login credentials or cannot be read: %v", err)
	}
	e.stop()
	e.config.DatabaseURL = restored
	bucket.fail = "GET"
	failedRestore := RestorePostgresIndex(archive, restored, staging)
	bucket.fail = ""
	err = RestorePostgresIndex(archive, restored, staging)
	e.boot()
	if failedRestore == nil || !strings.Contains(failedRestore.Error(), "unavailable in the staging bucket") {
		t.Fatalf("restore accepted a missing staged object: %v", failedRestore)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := RestorePostgresIndex(archive, restored, staging); err == nil {
		t.Fatal("restore accepted a running destination")
	}
	e.want("GET", "/v1/me", nil, 200, `"connected":false`)
	e.connect("Alice")
	if status, body := e.do("GET", "/api/v1/tables", nil, auth); status != 200 {
		t.Fatalf("restored API key: %d %s", status, body)
	}
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.rows(path, `SELECT x FROM sample`, "[[42]]")
	e.work()
	if j := e.job(); j.ID != "" {
		t.Fatalf("restored queue did not finish: %+v", j)
	}
	e.want("GET", path+"/files/queued", nil, 200)
	if err := e.store.Pause(true); err != nil {
		t.Fatal(err)
	}
	if paused, err := e.store.Paused(); err != nil || !paused {
		t.Fatalf("pause was not stored: %v", err)
	}
	if err := e.store.Suspend("Alice", true); err != nil {
		t.Fatal(err)
	}
	if users, err := e.store.Users(); err != nil || len(users) != 1 {
		t.Fatalf("operator users: %v, %v", users, err)
	}
	e.stop()
	err = RestorePostgresIndex(archive, restored, staging)
	e.boot()
	if err == nil || !strings.Contains(err.Error(), "destination index is not empty") {
		t.Fatalf("restore into populated index: %v", err)
	}
}
