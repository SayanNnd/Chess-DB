// Stores JSON under user:123, reads it back, and compares the bytes.
package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log"
	"os"

	chessdb "github.com/SayanNnd/Chess-DB/sdk/go"
)

func main() {
	token := os.Getenv("CHESSDB_TOKEN")
	if token == "" {
		log.Fatal("set CHESSDB_TOKEN to a project token")
	}
	db := chessdb.New(cmp.Or(os.Getenv("CHESSDB_URL"), "http://127.0.0.1:8497"), token)
	ctx := context.Background()

	want := []byte(`{"name":"Ada","client":"go"}`)
	if _, err := db.Put(ctx, "user:123", want, "application/json"); err != nil {
		log.Fatal(err)
	}
	got, contentType, err := db.Get(ctx, "user:123")
	if err != nil {
		log.Fatal(err)
	}
	if !bytes.Equal(got, want) || contentType != "application/json" {
		log.Fatalf("mismatch: got %q (%s)", got, contentType)
	}
	fmt.Printf("user:123 = %s\n", got)
}
