package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// oldIndex makes a data folder like earlier versions left it.
func oldIndex(t *testing.T, e *env, statements ...string) {
	t.Helper()
	db, err := openIndex(e.config.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
}

const projectsSchema = `CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, token_hash BLOB UNIQUE);
	CREATE TABLE entries (project_id INTEGER NOT NULL REFERENCES projects(id), key TEXT NOT NULL, content_type TEXT NOT NULL, size INTEGER NOT NULL,
		digest BLOB NOT NULL, games TEXT NOT NULL, study TEXT NOT NULL DEFAULT '', PRIMARY KEY (project_id, key));
	CREATE TABLE studies (id TEXT PRIMARY KEY, project_id INTEGER NOT NULL REFERENCES projects(id), owner TEXT NOT NULL);
	INSERT INTO projects VALUES (1, 'demo', x'01'), (2, 'other', x'02')`

const plainSchema = `CREATE TABLE entries (key TEXT PRIMARY KEY, content_type TEXT NOT NULL, size INTEGER NOT NULL,
		digest BLOB NOT NULL, games TEXT NOT NULL, study TEXT NOT NULL DEFAULT '', stored INTEGER);
	CREATE TABLE studies (id TEXT PRIMARY KEY, owner TEXT NOT NULL)`

// An index with values from before storages starts, keeps its rows and touches
// nothing else.
func TestUpgrade(t *testing.T) {
	for name, c := range map[string]struct {
		statements []string
		token      string
		rows       int
	}{
		"projects": {[]string{projectsSchema, `INSERT INTO studies VALUES ('oldstudy', 1, 'Tester')`,
			`INSERT INTO entries VALUES (1, 'a', 'text/plain', 10, x'00', '["one"]', 'oldstudy'), (2, 'a', 'text/plain', 10, x'00', '["two"]', 'oldstudy'),
				(1, 'b', 'text/plain', 5, x'00', '["local"]', '')`}, "lichess-1.token", 3},
		"no projects": {[]string{plainSchema, `INSERT INTO studies VALUES ('oldstudy', 'Tester')`,
			`INSERT INTO entries VALUES ('a', 'text/plain', 10, x'00', '["one"]', 'oldstudy', NULL)`}, "lichess.token", 1},
		"before Lichess": {[]string{`CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT);
			CREATE TABLE entries (project_id INTEGER, key TEXT, content_type TEXT, size INTEGER, digest BLOB, games TEXT);
			INSERT INTO entries VALUES (1, 'b', 'text/plain', 5, x'00', '["local"]')`}, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t)
			e.stop()
			e.config.Dir = t.TempDir()
			study := &fakeStudy{name: "Chess-DB", owner: "Tester", chapters: []fakeChapter{{"one", "1. e4 *"}, {"two", "1. d4 *"}}}
			e.f.studies["oldstudy"] = study
			oldIndex(t, e, c.statements...)
			local := filepath.Join(e.config.Dir, "games", "local.pgn")
			os.MkdirAll(filepath.Dir(local), 0o700)
			os.WriteFile(local, []byte("a game"), 0o600)
			if c.token != "" {
				e.f.tokens["lio_old"] = "Tester"
				data, _ := json.Marshal(map[string]string{"user": "Tester", "token": "lio_old"})
				sealed, err := protect(data)
				if err != nil {
					t.Fatal(err)
				}
				os.WriteFile(filepath.Join(e.config.Dir, c.token), sealed, 0o600)
			}
			e.boot()
			e.restart() // a second start changes nothing
			if copies, _ := filepath.Glob(filepath.Join(e.config.Dir, "index-before-upgrade-*.db")); len(copies) != 1 {
				t.Errorf("%d copies of the index", len(copies))
			}
			if n := e.number(`SELECT count(*) FROM old_entries`); n != c.rows {
				t.Errorf("%d rows left, want %d", n, c.rows)
			}
			if _, err := os.Stat(local); err != nil {
				t.Error("a local game file is gone")
			}
			if c.token == "" {
				e.want("GET", "/v1/me", nil, 200, `"connected":false`)
			} else {
				if _, err := os.Stat(filepath.Join(e.config.Dir, c.token)); err == nil {
					t.Error("the old login file is still there")
				}
				e.want("GET", "/v1/me", nil, 200, `"user":"Tester"`)
			}
			e.connect("Tester")
			e.create("New") // must leave the old study alone
			e.work()
			if len(study.chapters) != 2 || slices.ContainsFunc(e.f.calls, func(c string) bool { return strings.HasPrefix(c, "DELETE /api/study") }) {
				t.Error("the old study changed")
			}
		})
	}
}

// Version 2 had storages, and a table of old values that stays.
func TestUpgradeFromVersion2(t *testing.T) {
	e := linked(t)
	path, key := e.create("A")
	e.sql(path, `CREATE TABLE t (x)`)
	for _, s := range []string{`ALTER TABLE accounts DROP COLUMN auto_lock`, `ALTER TABLE accounts DROP COLUMN connected`, `ALTER TABLE sessions DROP COLUMN created`, `ALTER TABLE storages DROP COLUMN api_box`,
		`CREATE TABLE old_values (id INTEGER PRIMARY KEY, key TEXT)`, `INSERT INTO old_values VALUES (1, 'kept')`, `PRAGMA user_version = 2`} {
		if _, err := e.store.db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := OpenIndex(e.config.Dir); err == nil {
		t.Error("the operator's commands opened an index that was not upgraded")
	}
	e.restart()
	e.restart()
	e.want("PUT", "/v1/settings", map[string]int{"autoLock": 10}, 204)
	e.want("GET", "/v1/account", nil, 200, `"user":"Tester"`)
	e.want("POST", "/v1/open", map[string]string{"key": key}, 200)
	e.rows(path, `SELECT count(*) FROM t`, `[[0]]`)
	if e.number(`SELECT count(*) FROM old_values WHERE key = 'kept'`) != 1 {
		t.Error("an old value is gone")
	}
}
