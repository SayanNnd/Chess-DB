package server

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// The fake Lichess answers at once, so these measure this server only.

func benchDatabase(b *testing.B) (e *env, path, key string) {
	e = linked(b, func(c *Config) { c.Limits.UserGames, c.Limits.ServerGames, c.Limits.Requests = 1000, 1<<30, 1<<30 })
	path, key = e.create("Bench")
	e.sql(path, `CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT, city TEXT)`)
	for range 10 {
		e.sql(path, `INSERT INTO t (name, city) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 500) SELECT 'name ' || i, 'city ' || i % 50 FROM n`)
		e.sleep(day)
	}
	return e, path, key
}

func BenchmarkAPI(b *testing.B) {
	e, path, _ := benchDatabase(b)
	key := field[string](b, e.want("POST", path+"/apikey", nil, 201), "key")
	e.want("PUT", path+"/files/note", noise(4000), 201)
	header := map[string][]string{"Authorization": {"Bearer " + key}}
	for name, r := range map[string]struct {
		method, path string
		body         any
	}{
		"Select":   {"POST", "/sql", map[string]any{"sql": `SELECT * FROM t WHERE id = ?`, "params": []any{77}}},
		"Rows1000": {"POST", "/sql", map[string]any{"sql": `SELECT * FROM t LIMIT 1000`}},
		"Tables":   {"GET", "/tables", nil},
		"Files":    {"GET", "/files", nil},
		"File4KB":  {"GET", "/files/note", nil},
		"Export":   {"GET", "/export", nil},
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if status, out := e.do(r.method, "/api/v1"+r.path, r.body, header); status != 200 {
					b.Fatal(status, out)
				}
			}
		})
	}
	b.Run("Dashboard", func(b *testing.B) {
		for b.Loop() {
			e.want("GET", "/v1/me", nil, 200)
		}
	})
	b.Run("Parallel", func(b *testing.B) {
		b.RunParallel(func(p *testing.PB) {
			for p.Next() {
				e.do("POST", "/api/v1/sql", map[string]any{"sql": `SELECT * FROM t WHERE id = 77`}, header)
			}
		})
	})
}

func BenchmarkCommit(b *testing.B) {
	e, path, _ := benchDatabase(b)
	for b.Loop() {
		e.sleep(day)
		e.sql(path, `INSERT INTO t (name, city) VALUES ('Ada', 'London')`)
	}
}

func BenchmarkOpen(b *testing.B) {
	for _, commits := range []int{10, 100} {
		b.Run(fmt.Sprint(commits), func(b *testing.B) {
			e, path, key := benchDatabase(b)
			for range commits - 10 {
				e.sleep(day)
				e.sql(path, `INSERT INTO t (name, city) VALUES ('Ada', 'London')`)
			}
			b.ReportMetric(float64(len(e.f.ours())), "games")
			for b.Loop() {
				e.want("POST", path+"/lock", nil, 204)
				e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
			}
		})
	}
}

// TestMeasure prints the numbers in the README. Run it with MEASURE=1.
func TestMeasure(t *testing.T) {
	if os.Getenv("MEASURE") == "" {
		t.Skip("set MEASURE=1")
	}
	for _, size := range []int{10_000, 100_000, 1 << 20} {
		e := linked(t)
		path, key := e.create("A")
		data := noise(size)
		begin := time.Now()
		out := e.want("PUT", path+"/files/f?dry=1", data, 200)
		plan := time.Since(begin)
		games, calls := len(e.f.ours()), e.f.count("")
		e.do("PUT", path+"/files/f?queue=1", data, nil)
		days := 1
		for e.work(); e.number(`SELECT count(*) FROM jobs`) > 0; e.work() {
			e.sleep(day)
			days++
		}
		games, calls = len(e.f.ours())-games, e.f.count("")-calls
		e.want("POST", path+"/lock", nil, 204)
		begin = time.Now()
		e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
		open := time.Since(begin)
		before := e.f.count("")
		begin = time.Now()
		if e.want("GET", path+"/files/f", nil, 200) != string(data) {
			t.Fatal("the file came back different")
		}
		t.Logf("%d bytes: %d games, %d days, %d requests; planned in %v, storage opened in %v, read back in %v with %d requests\n%s",
			size, games, days, calls, plan, open, time.Since(begin), e.f.count("")-before, out)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("memory from the system %d MiB", m.Sys>>20)
}

// The first request of a program after a restart. Compare with API/Tables.
func BenchmarkAPIColdStart(b *testing.B) {
	e, path, _ := benchDatabase(b)
	header := map[string][]string{"Authorization": {"Bearer " + e.apiKey(path)}}
	before, n := e.f.count("GET"), 0
	for b.Loop() {
		e.store.unload("")
		n++
		if status, out := e.do("GET", "/api/v1/tables", nil, header); status != 200 {
			b.Fatal(status, out)
		}
	}
	b.ReportMetric(float64(e.f.count("GET")-before)/float64(n), "reads/op")
}
