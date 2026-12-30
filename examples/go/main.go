// An example: a note in the database and one as a file. Create an API key on
// the API page of an open storage, and set CHESSDB_API_KEY to it.
package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"os"

	chessdb "github.com/SayanNnd/Chess-DB/sdk/go"
)

func main() {
	ctx := context.Background()
	db := chessdb.New(cmp.Or(os.Getenv("CHESSDB_URL"), "http://127.0.0.1:8347"), os.Getenv("CHESSDB_API_KEY"))
	written, err := db.SQL(ctx, `CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, text TEXT); INSERT INTO notes (text) VALUES ('Hello')`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("stored in %d chess games\n", written.Games)
	reply, err := db.SQL(ctx, `SELECT id, text FROM notes WHERE text = ?`, "Hello")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(reply.Results[0].Rows)
	if err := db.Put(ctx, "notes/hello.txt", "text/plain", []byte("Hello")); err != nil {
		log.Fatal(err)
	}
	data, err := db.Get(ctx, "notes/hello.txt")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", data)
}
