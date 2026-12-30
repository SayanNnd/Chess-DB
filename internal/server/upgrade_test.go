package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SayanNnd/Chess-DB/codec"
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

func TestUpgrade(t *testing.T) {
	value := []byte("on lichess")
	sum := sha256.Sum256(value)
	digest := "x'" + hex.EncodeToString(sum[:]) + "'"
	for name, c := range map[string]struct {
		statements []string
		token      string
		keys       []string
	}{
		"projects": {[]string{projectsSchema, `INSERT INTO studies VALUES ('oldstudy', 1, 'Tester')`,
			`INSERT INTO entries VALUES (1, '12', 'text/plain', 10, ` + digest + `, '["CHAPTERS"]', 'oldstudy')`,
			`INSERT INTO entries VALUES (2, '12', 'text/plain', 10, ` + digest + `, '["CHAPTERS"]', 'oldstudy')`,
			`INSERT INTO entries VALUES (1, 'fun', 'text/plain', 5, x'00', '["local"]', '')`}, "lichess-1.token", []string{"12", "other:12"}},
		"no projects": {[]string{plainSchema, `INSERT INTO studies VALUES ('oldstudy', 'Tester')`,
			`INSERT INTO entries VALUES ('12', 'text/plain', 10, ` + digest + `, '["CHAPTERS"]', 'oldstudy', NULL)`}, "lichess.token", []string{"12"}},
		"before Lichess": {[]string{`CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT);
			CREATE TABLE entries (project_id INTEGER, key TEXT, content_type TEXT, size INTEGER, digest BLOB, games TEXT);
			INSERT INTO entries VALUES (1, 'fun', 'text/plain', 5, x'00', '["local"]')`}, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t)
			e.stop()
			e.config.Dir = t.TempDir()
			study := &fakeStudy{name: "Chess-DB", owner: "Tester"}
			var ids []string
			for _, game := range codec.Encode(value) {
				id := e.f.id()
				study.chapters = append(study.chapters, fakeChapter{id, strings.TrimSpace(game)})
				ids = append(ids, id)
			}
			e.f.studies["oldstudy"] = study
			for i := range c.statements {
				c.statements[i] = strings.ReplaceAll(c.statements[i], "CHAPTERS", strings.Join(ids, `","`))
			}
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
			if _, err := os.Stat(local); err != nil {
				t.Error("a local game file is gone")
			}
			if c.token == "" {
				e.want("GET", "/v1/me", nil, 200, `"connected":false`)
				return
			}
			if _, err := os.Stat(filepath.Join(e.config.Dir, c.token)); err == nil {
				t.Error("the old login file is still there")
			}
			e.want("GET", "/v1/me", nil, 200, `"user":"Tester"`)
			var list []oldValue
			json.Unmarshal([]byte(e.want("GET", "/v1/old", nil, 200)), &struct{ Values *[]oldValue }{&list})
			if len(list) != len(c.keys) {
				t.Fatalf("%+v", list)
			}
			for i, v := range list {
				if v.Key != c.keys[i] {
					t.Errorf("key %q, want %q", v.Key, c.keys[i])
				}
				path := "/v1/old/" + string(rune('0'+v.ID))
				e.want("GET", path, nil, 200, string(value))
				e.want("GET", path+"/games", nil, 200, `"san"`)
			}
			e.want("POST", "/v1/accept", nil, 204)
			e.create("New") // must leave the old study alone
			if len(study.chapters) != len(ids) || e.f.count("DELETE") != 0 {
				t.Error("the old study changed")
			}
			e.connect("Second")
			if out := e.want("GET", "/v1/old", nil, 200); strings.Contains(out, "12") {
				t.Error("another account sees the old values")
			}
		})
	}
}
