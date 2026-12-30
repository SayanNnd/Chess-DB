package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SayanNnd/Chess-DB/codec"
)

func TestCheck(t *testing.T) {
	encoded, err := codec.Encode([]byte("hi"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ pgn, want string }{
		{"[Event \"Live Chess\"]\n[Site \"Chess.com\"]\n\n1. e4 {[%clk 0:09:59.9]} 1... e5 {[%clk 0:09:58]} 2. Nf3 {[%clk 0:09:57]} 1-0\n",
			"parsed: 1 game(s), 3 half-moves, all legal\nChess_DB value: no ("},
		{encoded[0], "Chess_DB value: yes, 2 bytes\n"},
		{"1. e4 e5 2. Ke3 *", ""},
	} {
		path := filepath.Join(t.TempDir(), "game.pgn")
		if err := os.WriteFile(path, []byte(tc.pgn), 0o600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := check(path, &out)
		if (err != nil) != (tc.want == "") || !strings.Contains(out.String(), tc.want) {
			t.Errorf("got %q, %v; want %q", out.String(), err, tc.want)
		}
	}
}
