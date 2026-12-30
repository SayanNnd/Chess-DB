package memdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const limit = 2 << 20

func run(t *testing.T, image []byte, text string, params ...any) ([]Result, []byte) {
	t.Helper()
	r, out, err := Run(t.Context(), image, []Statement{{text, params}}, limit)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return r, out
}

func TestValuesComeBackAsWritten(t *testing.T) {
	_, image := run(t, nil, `CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, d DATE, ts TIMESTAMP, b BOOLEAN, x)`)
	if len(image) == 0 || len(image)%PageSize != 0 {
		t.Fatalf("image of %d bytes", len(image))
	}
	r, image := run(t, image, `INSERT INTO t (d, ts, b, x) VALUES (?, ?, ?, ?)`, "2026-01-02", "2026-01-02 03:04:05.6789", int64(1), []byte{0, 255})
	if r[0].Changes != 1 || r[0].LastID != 1 {
		t.Fatalf("%+v", r)
	}
	_, image = run(t, image, `INSERT INTO t (d, x) VALUES (?, ?), (NULL, 1e999)`, "", 1.5)
	r, same := run(t, image, `SELECT d, ts, b, x FROM t ORDER BY id; -- a comment
		SELECT count(*) AS n, 9007199254740993 FROM t;`)
	want := [][]any{{"2026-01-02", "2026-01-02 03:04:05.6789", int64(1), []byte{0, 255}}, {"", nil, nil, 1.5}, {nil, nil, nil, "+Inf"}}
	if len(r) != 2 || !reflect.DeepEqual(r[0].Rows, want) || !reflect.DeepEqual(r[1].Rows, [][]any{{int64(3), int64(9007199254740993)}}) || r[1].Columns[0] != "n" {
		t.Fatalf("%+v", r)
	}
	if &same[0] != &image[0] {
		t.Fatal("reading made a new image")
	}
	_, image = run(t, nil, `CREATE TABLE t (id INTEGER PRIMARY KEY, x); CREATE TABLE empty (x)`)
	for _, text := range []string{`UPDATE t SET x = 1 WHERE id = 99`, `DELETE FROM empty`} {
		if _, out := run(t, image, text); &out[0] != &image[0] {
			t.Fatalf("%s: a write that changes nothing made a new image", text)
		}
	}
}

func TestTransaction(t *testing.T) {
	_, image := run(t, nil, `CREATE TABLE t (x UNIQUE)`)
	before := bytes.Clone(image)
	if _, _, err := Run(t.Context(), image, []Statement{{SQL: `INSERT INTO t VALUES (1)`}, {SQL: `INSERT INTO t VALUES (1)`}}, limit); err == nil {
		t.Fatal("no error")
	}
	if !bytes.Equal(image, before) {
		t.Fatal("a failed transaction changed the image")
	}
	for _, s := range []Statement{{`SELECT ?`, nil}, {`SELECT 1`, []any{int64(1)}}, {"SELECT 1\x00", nil}, {`SELECT`, nil}} {
		if _, _, err := Run(t.Context(), image, []Statement{s}, limit); err == nil {
			t.Errorf("%q accepted", s.SQL)
		}
	}
}

func TestBlocked(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "out.db")
	_, image := run(t, nil, `CREATE TABLE t (x); INSERT INTO t VALUES (1)`)
	for _, text := range []string{
		`ATTACH '` + file + `' AS f`, `VACUUM INTO '` + file + `'`, `VACUUM`, `DETACH main`,
		`BEGIN`, `COMMIT`, `ROLLBACK`, `SAVEPOINT a`, `COMMIT; ATTACH '` + file + `' AS f`,
		`PRAGMA journal_mode=wal`, `PRAGMA writable_schema=on`, `PRAGMA temp_store=file`, `PRAGMA temp_store_directory='` + dir + `'`,
		`PRAGMA max_page_count=999999`, `PRAGMA hard_heap_limit=0`, `PRAGMA page_size=4096`, `PRAGMA trusted_schema=on`,
		`SELECT load_extension('x')`, `SELECT writefile('` + file + `', 'x')`, `SELECT readfile('` + file + `')`,
		`CREATE VIRTUAL TABLE v USING csv(filename='` + file + `')`, `CREATE VIRTUAL TABLE v USING dbstat`,
		`UPDATE sqlite_master SET sql = 'x'`, `INSERT INTO sqlite_dbpage VALUES (1, zeroblob(1024), 'main')`,
	} {
		if _, _, err := Run(t.Context(), image, []Statement{{SQL: text}}, limit); err == nil {
			t.Errorf("%s: accepted", text)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) > 0 {
		t.Errorf("files were written: %v", left)
	}
	// What stays available.
	run(t, image, `PRAGMA table_info(t); PRAGMA user_version = 3; SELECT * FROM pragma_table_list;
		CREATE VIRTUAL TABLE f USING fts5(a); INSERT INTO f VALUES ('some words'); SELECT * FROM f WHERE f MATCH 'words'; DROP TABLE f`)
}

func TestLimits(t *testing.T) {
	try := func(text string, max int) error {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, _, err := Run(ctx, nil, []Statement{{SQL: text}}, max)
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%.60s: took %v", text, d)
		}
		return err
	}
	// The second one returns a row before it runs on.
	for _, text := range []string{
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT count(*) FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT i FROM n WHERE i = 1 OR i < 0`,
	} {
		if err := try(text, limit); !errors.Is(err, ErrTime) {
			t.Errorf("endless query: %v", err)
		}
	}
	if err := try(`CREATE TABLE t (x); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 100000) INSERT INTO t SELECT randomblob(500) FROM n`, 200<<10); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Errorf("large database: %v", err)
	}
	if err := try(`SELECT randomblob(100000000)`, limit); err == nil {
		t.Error("large value accepted")
	}
	r, _ := run(t, nil, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 5000) SELECT i FROM n; SELECT 1`)
	if len(r[0].Rows) != maxRows || !r[0].Truncated || len(r) != 2 {
		t.Errorf("%d rows, truncated %v", len(r[0].Rows), r[0].Truncated)
	}
	r, _ = run(t, nil, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 50) SELECT hex(zeroblob(50000)) FROM n`)
	if len(r[0].Rows) > 12 || !r[0].Truncated {
		t.Errorf("%d large rows", len(r[0].Rows))
	}
}

func TestMemoryLimit(t *testing.T) {
	// Sorts far more than the heap limit.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, _, err := Run(ctx, nil, []Statement{{SQL: `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 400) SELECT zeroblob(1000000) AS b, i FROM n ORDER BY i DESC, b`}}, limit)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("got %v", err)
	}
	run(t, nil, `SELECT 1`)
}

func BenchmarkInsert(b *testing.B) {
	_, image, err := Run(b.Context(), nil, []Statement{{SQL: `CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT);
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 5000) INSERT INTO t SELECT i, 'name ' || i FROM n`}}, limit)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(len(image)), "image-bytes")
	for b.Loop() {
		if _, _, err := Run(b.Context(), image, []Statement{{`INSERT INTO t (name) VALUES (?)`, []any{fmt.Sprint("x")}}}, limit); err != nil {
			b.Fatal(err)
		}
	}
}
