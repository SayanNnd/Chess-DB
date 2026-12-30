package server

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"testing"

	chessdb "github.com/SayanNnd/Chess-DB/sdk/go"
)

func TestClients(t *testing.T) {
	e := linked(t)
	path, _ := e.create("A")
	key := field[string](t, e.want("POST", path+"/apikey", nil, 201), "key")

	t.Run("go", func(t *testing.T) {
		ctx := t.Context()
		db := chessdb.New(e.web.URL, key)
		reply, err := db.SQL(ctx, `SELECT ?, ?, ?`, nil, "x", []byte{0, 255})
		if err != nil || !reflect.DeepEqual(reply.Results[0].Rows, [][]any{{nil, "x", []byte{0, 255}}}) {
			t.Fatalf("%v %v", reply, err)
		}
		if err := db.Put(ctx, "go/ä b?.bin", "", []byte{1, 0}); err != nil {
			t.Fatal(err)
		}
		if data, err := db.Get(ctx, "go/ä b?.bin"); err != nil || !bytes.Equal(data, []byte{1, 0}) {
			t.Fatal(data, err)
		}
		if list, err := db.Files(ctx, "go/"); err != nil || len(list) != 1 || list[0].Name != "go/ä b?.bin" {
			t.Fatal(list, err)
		}
		var failed *chessdb.Error
		if err := db.Put(ctx, "big", "", noise(20<<10)); !errors.As(err, &failed) || failed.Status != 413 {
			t.Fatal(err)
		}
		if queued, err := db.PutQueued(ctx, "big", "", noise(20<<10)); err != nil || !queued {
			t.Fatal(queued, err)
		}
		if err := db.Delete(ctx, "go/ä b?.bin"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Get(ctx, "go/ä b?.bin"); !errors.As(err, &failed) || failed.Status != 404 {
			t.Fatal(err)
		}
	})
	for name, args := range map[string][]string{
		"js": {"node", "../../sdk/js/test.mjs"}, "js example": {"node", "../../examples/js/main.mjs"},
		"python": {"python", "../../sdk/python/test.py"}, "go example": {"go", "run", "../../examples/go"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath(args[0]); err != nil {
				t.Skip(args[0] + " is not installed")
			}
			cmd := exec.Command(args[0], args[1:]...)
			cmd.Env = append(os.Environ(), "CHESSDB_URL="+e.web.URL, "CHESSDB_API_KEY="+key, "PYTHONDONTWRITEBYTECODE=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}
