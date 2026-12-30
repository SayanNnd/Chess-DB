package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// downgrade rebuilds the index as it was when projects had their own keys:
// keys "NAME/key" become the key of that project.
func downgrade(t *testing.T, e *env, projects ...string) {
	t.Helper()
	exec := func(query string, args ...any) {
		if _, err := e.store.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, token_hash BLOB UNIQUE)`)
	exec(`ALTER TABLE entries RENAME TO e`)
	exec(`ALTER TABLE studies RENAME TO s`)
	exec(`CREATE TABLE entries (project_id INTEGER NOT NULL REFERENCES projects(id), key TEXT NOT NULL, content_type TEXT NOT NULL,
		size INTEGER NOT NULL, digest BLOB NOT NULL, games TEXT NOT NULL, study TEXT NOT NULL DEFAULT '', PRIMARY KEY (project_id, key))`)
	exec(`CREATE TABLE studies (id TEXT PRIMARY KEY, project_id INTEGER NOT NULL REFERENCES projects(id), owner TEXT NOT NULL)`)
	for i, name := range projects {
		exec(`INSERT INTO projects VALUES (?, ?, ?)`, i+1, name, []byte(name))
		exec(`INSERT INTO entries SELECT ?, substr(key, length(?) + 2), content_type, size, digest, games, study
			FROM e WHERE key LIKE ? || '/%'`, i+1, name, name)
	}
	exec(`INSERT INTO studies SELECT id, 1, owner FROM s`)
	exec(`DROP TABLE e`)
	exec(`DROP TABLE s`)
	e.stop()
	os.Rename(filepath.Join(e.dir, "lichess.token"), filepath.Join(e.dir, "lichess-1.token"))
}

func TestUpgradeFromProjects(t *testing.T) {
	e, f := startLinked(t)
	put := func(key, value string, lichess bool) {
		if _, err := e.store.Put(t.Context(), key, "text/plain", []byte(value), lichess); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("k", 128)
	put("demo/12", "on lichess", true)
	put("demo/fun", "local", false)
	put("demo/"+long, "long 1", false)
	put("other/fun", "other local", false)
	put("other/other:fun", "already named like a renamed key", false)
	put("other/"+long, "long 2", false)
	put("third/fun", "third", true)
	downgrade(t, e, "demo", "other", "third")

	e = start(t, e.dir)
	e.store.lichess.base = f.url
	check := func() {
		t.Helper()
		e.want("GET", "/v1/keys/12", "", 200, "on lichess")
		e.want("GET", "/v1/keys/fun", "", 200, "local")
		e.want("GET", "/v1/keys/other:fun", "", 200, "already named like a renamed key")
		e.want("GET", "/v1/keys/other:fun-2", "", 200, "other local")
		e.want("GET", "/v1/keys/third:fun", "", 200, "third")
		e.want("GET", "/v1/keys/"+long, "", 200, "long 1")
		e.want("GET", "/v1/keys/"+("other:" + long)[:128], "", 200, "long 2")
	}
	check()
	if list, err := e.store.List(t.Context()); err != nil || len(list) != 7 {
		t.Fatalf("%d keys, %v", len(list), err)
	}
	// Replacing and deleting still reach the old study.
	e.want("PUT", "/v1/keys/third:fun?store=lichess", "new", 204, "")
	e.want("PUT", "/v1/keys/third:fun", "third", 204, "")
	e.stop()

	e = start(t, e.dir)
	e.store.lichess.base = f.url
	check()
	copies, _ := filepath.Glob(filepath.Join(e.dir, "index-before-upgrade-*.db"))
	if len(copies) != 1 {
		t.Fatalf("%d saved indexes, want 1", len(copies))
	}

	// The saved index still upgrades by itself.
	saved := t.TempDir()
	data, err := os.ReadFile(copies[0])
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(saved, "index.db"), data, 0o600)
	os.CopyFS(filepath.Join(saved, "games"), os.DirFS(filepath.Join(e.dir, "games")))
	start(t, saved).want("GET", "/v1/keys/fun", "", 200, "local")
}
