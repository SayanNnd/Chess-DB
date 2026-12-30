package codec

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"math/rand"
	"os"
	"regexp"
	"strings"
	"testing"
)

func random(seed int64, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func TestOpeningMoves(t *testing.T) {
	g := newGame()
	if g.total != 20 || carries(g.total) != 4 || g.pick(3).uci() != "b1c3" {
		t.Fatalf("got %d moves, index 3 = %s", g.total, g.pick(3).uci())
	}
	// Indices 16 to 19 are legal chess but carry no value.
	if _, err := Decode("1. " + g.pick(16).uci()[2:] + " *"); err == nil || !strings.Contains(err.Error(), "carries no valid data") {
		t.Fatalf("index 16: %v", err)
	}
}

// special reports which special moves a value's games contain.
func special(t *testing.T, pgn string) (castle, enPassant, promotion bool) {
	games, err := Split(pgn)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range games {
		one.replay(func(g *game, m move) error {
			piece := g.pieceAt(g.side(), m.from)
			castle = castle || piece == king && (m.to-m.from == 16 || m.from-m.to == 16)
			enPassant = enPassant || piece == pawn && m.to == square(g.ep)
			promotion = promotion || m.promo >= 0
			return nil
		})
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
		out, err := Decode(Join(Encode(in)))
		if err != nil || !bytes.Equal(in, out) {
			t.Fatalf("%d bytes: %v", len(in), err)
		}
	}
	if c, e, p := special(t, Join(Encode(random(0, 4000)))); !c || !e || !p {
		t.Errorf("sample misses special moves: castling %v, en passant %v, promotion %v", c, e, p)
	}
}

func TestEarlyEndAndMidByteBoundary(t *testing.T) {
	type span struct{ start, moves int }
	var games []span
	traces, err := Trace(Join(Encode(random(0, 4000))), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range traces {
		games = append(games, span{g.BitOffset, len(g.Moves)})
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
	pgn := Join(Encode(data))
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
	games := Encode(random(5, 900))
	if len(games) < 4 {
		t.Fatalf("need several games, got %d", len(games))
	}
	small := Encode([]byte("abc"))[0]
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
	if n := len(games[0].Moves); n != 7 {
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

// The checksum and the files in testdata come from the version that used the
// chess library, so games stored back then stay readable.
func TestSameGamesAsBefore(t *testing.T) {
	sum := sha256.Sum256([]byte(Join(Encode(random(1, 64<<10)))))
	if got := hex.EncodeToString(sum[:]); got != "9b25dc25ae2d2d876ed23e3b2214417331fb5500a74a287286d0f8e01792544c" {
		t.Errorf("64 KiB of random bytes become other games than before: %s", got)
	}
	var want strings.Builder
	for i := range 10 {
		fmt.Fprintf(&want, "row %d, some text value %d\n", i+1, i+1)
	}
	for file, key := range map[string][]byte{"compressed.pgn": nil, "encrypted.pgn": random(7, KeySize)} {
		pgn, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := DecodeWithKey(string(pgn), key); err != nil || string(got) != want.String() {
			t.Errorf("%s: %q, %v", file, got, err)
		}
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
		compressed := string(p.data[:4]) == magicDeflate
		if compressed != c.compressed || p.Size() > len(c.value) {
			t.Errorf("%s: compressed %v, %d of %d bytes", name, compressed, p.Size(), len(c.value))
		}
	}
}

func TestEncryption(t *testing.T) {
	key, other := random(7, KeySize), random(8, KeySize)
	for name, value := range map[string][]byte{
		"empty": {}, "tiny": []byte("hello"), "binary": random(2, 500), "text": bytes.Repeat([]byte("some text, "), 50),
	} {
		p, err := Seal(value, key)
		if err != nil {
			t.Fatal(err)
		}
		if limit := Pack(value).Size() + 29; p.Size() != limit {
			t.Errorf("%s: %d bytes, want %d", name, p.Size(), limit)
		}
		if again, _ := Seal(value, key); bytes.Equal(again.data, p.data) {
			t.Errorf("%s: nonce used twice", name)
		}
		games := p.Games("")
		pgn := Join(games)
		if back, err := DecodeWithKey(pgn, key); err != nil || !bytes.Equal(back, value) {
			t.Errorf("%s: %q, %v", name, back, err)
		}
		if traces, err := Trace(pgn, key); err != nil || len(traces) != len(games) {
			t.Errorf("%s: %d games traced, %v", name, len(traces), err)
		}
		if back, err := Decode(pgn); err != ErrEncrypted || back != nil {
			t.Errorf("%s without a key: %q, %v", name, back, err)
		}
		if back, err := DecodeWithKey(pgn, other); err != ErrWrongKey || back != nil {
			t.Errorf("%s with another key: %q, %v", name, back, err)
		}
		// Changed bytes behind a corrected checksum reach the authentication.
		for _, i := range []int{0, 12, p.Size() - 1} {
			stored := bytes.Clone(p.data[headerSize:])
			stored[i] ^= 1
			if back, err := pack(magicSealed, stored, crc32.ChecksumIEEE(stored)).Value(key); err != ErrWrongKey || back != nil {
				t.Errorf("%s with byte %d changed: %q, %v", name, i, back, err)
			}
		}
	}
	if _, err := Seal(nil, key[:16]); err == nil {
		t.Error("accepted a short key")
	}
	if _, err := pack(magicSealed, nil, 0).Value(key); err != ErrWrongKey {
		t.Errorf("no content: %v", err)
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
	games := func(stored []byte, original int) string {
		return Join(pack(magicDeflate, stored, crc32.ChecksumIEEE(make([]byte, original))).Games(""))
	}
	good := deflate(500)
	if v, err := Decode(games(good, 500)); err != nil || len(v) != 500 {
		t.Fatalf("control: %d bytes, %v", len(v), err)
	}
	flipped := bytes.Clone(good)
	flipped[len(flipped)/2] ^= 0x10
	for name, c := range map[string]struct {
		pgn, want string
	}{
		"bomb":      {games(deflate(20*MaxCompressed), 20*MaxCompressed), "expands to more"},
		"one over":  {games(deflate(MaxCompressed+1), MaxCompressed+1), "expands to more"},
		"wrong sum": {games(good, 501), "checksum"},
		"flipped":   {games(flipped, 500), ""},
		"cut":       {games(good[:len(good)-2], 500), "decompress"},
		"trailing":  {games(append(bytes.Clone(good), 1), 500), "extra bytes"},
		"empty":     {games(nil, 0), "decompress"},
	} {
		if v, err := Decode(c.pgn); err == nil || v != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %d bytes, %v", name, len(v), err)
		}
		if _, err := Trace(c.pgn, nil); err == nil {
			t.Errorf("%s: trace accepted", name)
		}
	}
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte("seed"))
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := Decode(Join(Encode(in)))
		if err != nil || !bytes.Equal(in, out) {
			t.Fatal(err)
		}
	})
}

func BenchmarkEncode64KiB(b *testing.B) {
	data := random(1, 64<<10)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		Encode(data)
	}
}

func BenchmarkDecode64KiB(b *testing.B) {
	data := random(1, 64<<10)
	pgn := Join(Encode(data))
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Decode(pgn); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSealText64KiB(b *testing.B) {
	text, key := []byte(strings.Repeat("name,city,42\n", 5041)), random(7, KeySize)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		if _, err := Seal(text, key); err != nil {
			b.Fatal(err)
		}
	}
}
