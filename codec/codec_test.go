package codec

import (
	"bytes"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"github.com/corentings/chess/v2"
)

func mustEncode(t testing.TB, data []byte) []string {
	t.Helper()
	games, err := Encode(data)
	if err != nil {
		t.Fatal(err)
	}
	return games
}

func random(seed int64, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func TestOpeningMoves(t *testing.T) {
	list, k := candidates(chess.StartingPosition())
	if len(list) != 20 || k != 4 || list[3].uci != "b1c3" {
		t.Fatalf("got %d moves, %d bits, index 3 = %s", len(list), k, list[3].uci)
	}
	for i := range 16 {
		g := chess.NewGame()
		if err := g.Move(&list[i].move, nil); err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(g.String())
		if err != nil {
			t.Fatal(err)
		}
		uci := parsed[0].Moves()[0].String()
		if uci != list[i].uci {
			t.Fatalf("value %d: played %s, parsed %s", i, list[i].uci, uci)
		}
	}
	// Indices 16 to 19 are legal chess but carry no value.
	if _, err := Decode("1. " + list[16].uci[2:] + " *"); err == nil || !strings.Contains(err.Error(), "carries no valid data") {
		t.Fatalf("index 16: %v", err)
	}
}

func TestKnownPositions(t *testing.T) {
	for _, tc := range []struct {
		name, fen string
		bits      int
		want      []string
	}{
		{"forced", "7k/8/8/8/8/8/1q6/K7 w - - 0 1", 0, []string{"a1b2"}},
		{"castling", "r3k2r/8/8/8/8/8/8/R3K2R w KQkq - 0 1", 4, []string{"e1c1", "e1g1"}},
		{"en passant", "4k3/8/8/3pP3/8/8/8/4K3 w - d6 0 2", 2, []string{"e5d6"}},
		{"promotion", "7k/P7/8/8/8/8/8/K7 w - - 0 1", 2, []string{"a7a8b", "a7a8n", "a7a8q", "a7a8r"}},
	} {
		option, err := chess.FEN(tc.fen)
		if err != nil {
			t.Fatal(err)
		}
		list, k := candidates(chess.NewGame(option).Position())
		if k != tc.bits {
			t.Errorf("%s: %d legal moves carry %d bits, want %d", tc.name, len(list), k, tc.bits)
		}
		found := []string{}
		for i, c := range list {
			if i > 0 && list[i-1].uci >= c.uci {
				t.Errorf("%s: moves out of order", tc.name)
			}
			for _, w := range tc.want {
				if w == c.uci {
					found = append(found, c.uci)
				}
			}
		}
		if strings.Join(found, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s: found %v, want %v", tc.name, found, tc.want)
		}
	}
}

// special reports which special moves a value's games contain.
func special(t *testing.T, pgn string) (castle, enPassant, promotion bool) {
	games, err := Parse(pgn)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range games {
		for _, m := range g.Moves() {
			castle = castle || m.HasTag(chess.KingSideCastle) || m.HasTag(chess.QueenSideCastle)
			enPassant = enPassant || m.HasTag(chess.EnPassant)
			promotion = promotion || m.Promo() != chess.NoPieceType
		}
	}
	return
}

func TestRoundTrip(t *testing.T) {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	inputs := [][]byte{{}, []byte("hello, chess\n"), {0, 0, 0, 1}, make([]byte, 500), all, random(0, 4000)}
	for n := range 40 {
		inputs = append(inputs, random(int64(n), n))
	}
	for _, in := range inputs {
		out, err := Decode(Join(mustEncode(t, in)))
		if err != nil || !bytes.Equal(in, out) {
			t.Fatalf("%d bytes: %v", len(in), err)
		}
	}
	if c, e, p := special(t, Join(mustEncode(t, random(0, 4000)))); !c || !e || !p {
		t.Errorf("sample misses special moves: castling %v, en passant %v, promotion %v", c, e, p)
	}
}

func TestEarlyEndAndMidByteBoundary(t *testing.T) {
	type span struct{ start, moves int }
	var games []span
	_, err := decode(Join(mustEncode(t, random(0, 4000))), func(game, offset int, _ *chess.Game, _ candidate, _ int, _ string) {
		if game > len(games) {
			games = append(games, span{offset, 0})
		}
		games[game-1].moves++
	})
	if err != nil {
		t.Fatal(err)
	}
	early, midByte := false, false
	for i, g := range games {
		early = early || i < len(games)-1 && g.moves < maxHalfMoves
		midByte = midByte || g.start%8 != 0
	}
	if !early || !midByte {
		t.Fatalf("early ending %v, mid-byte boundary %v in %d games", early, midByte, len(games))
	}
}

func TestMovesAloneSuffice(t *testing.T) {
	data := random(3, 700)
	pgn := Join(mustEncode(t, data))
	changed := strings.ReplaceAll(pgn, `[White "?"]`, `[White "Someone \"Else\""]`)
	changed = regexp.MustCompile(`(\d+\. \S+)`).ReplaceAllString(changed, "$1 {[%clk 0:09:58]} ")
	changed = regexp.MustCompile(`(\d+)\. (\S+)`).ReplaceAllString(changed, "\r\n$1.  $2")
	reflowed := regexp.MustCompile(`(\S+ \S+ \S+) `).ReplaceAllString(pgn[strings.Index(pgn, "1. "):], "$1\n")
	reflowed = pgn[:strings.Index(pgn, "1. ")] + reflowed
	for name, text := range map[string]string{"comments and tags": changed, "reflowed": reflowed, "BOM": "\ufeff" + pgn} {
		out, err := Decode(text)
		if err != nil || !bytes.Equal(out, data) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRejectsDamage(t *testing.T) {
	games := mustEncode(t, random(5, 900))
	if len(games) < 4 {
		t.Fatalf("need several games, got %d", len(games))
	}
	small := mustEncode(t, []byte("abc"))[0]
	last := strings.LastIndex(small, " ")
	swap := append([]string{games[1], games[0]}, games[2:]...)
	swapLater := append([]string{games[0], games[2], games[1]}, games[3:]...)
	cut := append([]string{}, games...)
	cut[1] = cut[1][:strings.LastIndex(cut[1], ". ")-3] + " *"
	other := "Nc3"
	if strings.Contains(small, "1. Nc3") {
		other = "Nf3"
	}
	for name, pgn := range map[string]string{
		"empty":           "",
		"not PGN":         "hello",
		"altered move":    regexp.MustCompile(`1\. \S+`).ReplaceAllString(small, "1. "+other),
		"illegal move":    regexp.MustCompile(`1\. \S+`).ReplaceAllString(small, "1. Ke2"),
		"dropped first":   Join(games[1:]),
		"dropped middle":  Join(append(append([]string{}, games[:1]...), games[2:]...)),
		"dropped last":    Join(games[:len(games)-1]),
		"swapped first":   Join(swap),
		"swapped later":   Join(swapLater),
		"short game":      Join(cut),
		"duplicated game": Join(append(append([]string{}, games...), games[0])),
		"missing result":  small[:last],
		"text after":      small + " e4",
		"line after":      small + "\ne4\n",
		"text before":     "e4 e5\n" + small,
		"junk in moves":   strings.Replace(small, " 2. ", " @ 2. ", 1),
		"other start":     "[FEN \"4k3/8/8/8/8/8/8/4K3 w - - 0 1\"]\n" + small,
		"no moves":        "[Event \"x\"]\n\n*\n",
	} {
		if out, err := Decode(pgn); err == nil || out != nil {
			t.Errorf("%s: accepted, or returned data with %v", name, err)
		}
	}
}

// The fixture is hand-written in Chess.com's export format; it is not a downloaded game.
func TestChessComFormat(t *testing.T) {
	games, err := Parse(`[Event "Live Chess"]
[Site "Chess.com"]
[Date "2026.01.02"]
[Round "-"]
[White "a"]
[Black "b"]
[Result "1-0"]
[CurrentPosition "r1bqkb1r/pppp1Qpp/2n2n2/4p3/2B1P3/8/PPPP1PPP/RNB1K1NR b KQkq - 0 4"]
[ECO "C23"]
[TimeControl "600"]
[Termination "a won by checkmate"]
[Link "https://www.chess.com/game/live/1"]

1. e4 {[%clk 0:09:59.9]} 1... e5 {[%clk 0:09:58.1]} 2. Bc4 {[%clk 0:09:57]} 2... Nc6 {[%clk 0:09:50]} 3. Qh5 {[%clk 0:09:55]} 3... Nf6 {[%clk 0:09:40]} 4. Qxf7# {[%clk 0:09:50]} 1-0
`)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(games[0].Moves()); n != 7 {
		t.Fatalf("got %d moves", n)
	}
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte("seed"))
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := Decode(Join(mustEncode(t, in)))
		if err != nil || !bytes.Equal(in, out) {
			t.Fatal(err)
		}
	})
}

func Benchmark64KiB(b *testing.B) {
	data := random(1, 64<<10)
	for b.Loop() {
		if _, err := Decode(Join(mustEncode(b, data))); err != nil {
			b.Fatal(err)
		}
	}
}
