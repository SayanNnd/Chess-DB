package codec

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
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
	inputs := [][]byte{bytes.Repeat([]byte("chess"), 5000), make([]byte, MaxCompressed), {}, []byte("hello, chess\n"), {0, 0, 0, 1}, make([]byte, 500), all, random(0, 4000)}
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
	_, err := read(Join(mustEncode(t, random(0, 4000))), func(game, offset int, _ *chess.Game, _ candidate, _ int, _ string) {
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

func TestReadsValuesFromBeforeCompression(t *testing.T) {
	want := strings.TrimSuffix(strings.Repeat("chess ", 8), " ")
	const pgn = "1. b3 b6 2. b4 Nc6 3. b5 Rb8 4. Nc3 a6 5. Rb1 a5 6. a3 a4 7. Ra1 Ra8 8. Ra2 Ra5 9. Ra1 Ra6 10. Ra2 Ra5 11. Ra1 Ra6 12. bxa6 g5 13. d4 d6 14. Ra2 Nb8 15. Bd2 c6 16. Ra1 Bf5 17. Nb1 c5 18. Ba5 Qc7 19. Nc3 Qc8 20. Qd2 Qe6 21. f3 Qf6 22. Ra2 Qg6 23. Qd3 Bg7 24. Bxb6 d5 25. Qb5+ Nd7 26. Ne4 e5 27. Qa5 c4 28. Nf2 Bh6 29. Qb5 Ke7 30. Qb1 e4 31. Qa1 e3 32. Qc3 Nc5 33. Ra1 Kf6 34. Ba7 Be6 35. Ra2 Ke7 36. Qxc4 Qh5 37. Qxd5 Bh3 38. Nd3 Nxa6 39. c4 Nc7 40. Nf2 Na6 41. Nd3 Kf6 42. Qe5+ Kg6 43. Qxe3 Nc7 44. Bb6 Na6 45. Qe5 Bxg2 46. e3 Nc7 47. Rf2 f6 48. Nb4 Kg7 49. Kd1 Bxf3+ 50. Kc1 Be4 51. d5 Bf3 52. Nc6 Nb5 53. Qb8 Nc7 54. Kb1 Bd1 55. Bd4 Na8 56. Qe8 Qf3 57. Nb8 Qe2 58. Bc3 Qf3 59. Be1 Qg2 60. Qf7+ *"
	got, err := Decode(pgn)
	if err != nil || string(got) != want {
		t.Fatalf("%q, %v", got, err)
	}
	if n := Pack([]byte(want)).Size(); n >= len(want) {
		t.Fatalf("sample is stored as %d bytes, so it does not test the old format", n)
	}
}

func TestCompressesOnlyWhenSmaller(t *testing.T) {
	for name, c := range map[string]struct {
		value      []byte
		compressed bool
	}{
		"empty":          {nil, false},
		"tiny":           {[]byte("hello"), false},
		"incompressible": {random(1, 3000), false},
		"text":           {bytes.Repeat([]byte("some text, "), 50), true},
		"over the cap":   {make([]byte, MaxCompressed+1), false},
	} {
		p := Pack(c.value)
		if p.compressed() != c.compressed || p.Size() > len(c.value) {
			t.Errorf("%s: compressed %v, %d of %d bytes", name, p.compressed(), p.Size(), len(c.value))
		}
	}
}

func TestRejectsBadCompression(t *testing.T) {
	deflate := func(n int) []byte {
		var b bytes.Buffer
		w, _ := flate.NewWriter(&b, flate.BestCompression)
		w.Write(make([]byte, n))
		w.Close()
		return b.Bytes()
	}
	pack := func(stored []byte, original int) string {
		data := binary.BigEndian.AppendUint64([]byte(magicDeflate), uint64(len(stored)))
		data = binary.BigEndian.AppendUint32(data, crc32.ChecksumIEEE(make([]byte, original)))
		games, err := Packed{append(data, stored...)}.Games()
		if err != nil {
			t.Fatal(err)
		}
		return Join(games)
	}
	good := deflate(500)
	if v, err := Decode(pack(good, 500)); err != nil || len(v) != 500 {
		t.Fatalf("control: %d bytes, %v", len(v), err)
	}
	flipped := bytes.Clone(good)
	flipped[len(flipped)/2] ^= 0x10
	for name, c := range map[string]struct {
		pgn, want string
	}{
		"bomb":      {pack(deflate(20*MaxCompressed), 20*MaxCompressed), "expands to more"},
		"one over":  {pack(deflate(MaxCompressed+1), MaxCompressed+1), "expands to more"},
		"wrong sum": {pack(good, 501), "checksum"},
		"flipped":   {pack(flipped, 500), ""},
		"cut":       {pack(good[:len(good)-2], 500), "decompress"},
		"trailing":  {pack(append(bytes.Clone(good), 1), 500), "extra bytes"},
		"empty":     {pack(nil, 0), "decompress"},
	} {
		if v, err := Decode(c.pgn); err == nil || v != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %d bytes, %v", name, len(v), err)
		}
		if _, err := Trace(c.pgn, 1); err == nil {
			t.Errorf("%s: trace accepted", name)
		}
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
