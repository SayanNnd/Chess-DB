package codec

import (
	"slices"
	"strings"
	"testing"

	"github.com/corentings/chess/v2"
)

// fromFEN is enough for test positions with legal castling rights.
func fromFEN(t *testing.T, fen string) *game {
	t.Helper()
	part := strings.Fields(fen)
	p := position{ep: int8(none), black: part[1] == "b"}
	for r, row := range strings.Split(part[0], "/") {
		f := 0
		for _, c := range row {
			if c >= '1' && c <= '8' {
				f += int(c - '0')
				continue
			}
			side := 0
			if c >= 'a' {
				side, c = 1, c-'a'+'A'
			}
			p.pieces[side][strings.IndexRune(pieceLetters, c)] |= 1 << (f*8 + 7 - r)
			f++
		}
	}
	for i, sq := range []square{h1, a1, h8, a8} {
		if strings.Contains(part[2], "KQkq"[i:i+1]) {
			p.castle |= 1 << sq
		}
	}
	if part[3] != "-" {
		p.ep = int8(square(part[3][0]-'a')*8 + square(part[3][1]-'1'))
	}
	g := &game{position: p, result: "*"}
	g.moves(&g.choices)
	return g
}

func perft(p position, depth int) (n int) {
	var c choices
	p.moves(&c)
	if depth == 1 {
		return c.total
	}
	for i := range c.total {
		next := p
		next.play(c.pick(i))
		n += perft(next, depth-1)
	}
	return n
}

// The positions and counts are the published ones from the Chess Programming Wiki.
func TestPerft(t *testing.T) {
	for _, tc := range []struct {
		fen   string
		depth int
		want  int
	}{
		{"rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1", 5, 4865609},
		{"r3k2r/p1ppqpb1/bn2pnp1/3PN3/1p2P3/2N2Q1p/PPPBBPPP/R3K2R w KQkq - 0 1", 4, 4085603},
		{"8/2p5/3p4/KP5r/1R3p1k/8/4P1P1/8 w - - 0 1", 5, 674624},
		{"r3k2r/Pppp1ppp/1b3nbN/nP6/BBP1P3/q4N2/Pp1P2PP/R2Q1RK1 w kq - 0 1", 4, 422333},
		{"rnbq1k1r/pp1Pbppp/2p5/8/2B5/8/PPP1NnPP/RNBQK2R w KQ - 1 8", 4, 2103487},
		{"r4rk1/1pp1qppp/p1np1n2/2b1p1B1/2B1P1b1/P1NP1N2/1PP1QPPP/R4RK1 w - - 0 10", 4, 3894594},
	} {
		if n := perft(fromFEN(t, tc.fen).position, tc.depth); n != tc.want {
			t.Errorf("%s at depth %d: %d positions, want %d", tc.fen, tc.depth, n, tc.want)
		}
	}
}

// TestAgainstLibrary plays the games of random values in the chess library as
// well, and compares moves, their order, texts and results at every step.
func TestAgainstLibrary(t *testing.T) {
	ends := map[chess.Method]int{}
	n := 400
	if testing.Short() {
		n = 20
	}
	// Moves picked among few keep pieces shuffling, which ends in repetitions
	// and long endgames that random play rarely reaches.
	for seed := range n {
		pick := random(int64(seed), 700)
		ours, theirs := newGame(), chess.NewGame()
		for step := 0; step < len(pick) && theirs.Outcome() == chess.NoOutcome; step++ {
			legal := theirs.ValidMoves()
			slices.SortFunc(legal, func(a, b chess.Move) int { return strings.Compare(a.String(), b.String()) })
			if len(legal) != ours.total {
				t.Fatalf("seed %d step %d: %d moves, want %d", seed, step, ours.total, len(legal))
			}
			for i := range legal {
				m := ours.pick(i)
				if m.uci() != legal[i].String() || ours.index(m) != i {
					t.Fatalf("seed %d step %d: move %d is %s (index %d), want %s", seed, step, i, m.uci(), ours.index(m), legal[i].String())
				}
			}
			i := int(pick[step]) % len(legal)
			switch seed % 4 {
			case 1: // prefer the first moves
				i = int(pick[step]) % min(len(legal), 2)
			case 2: // prefer captures
				for j := range legal {
					if legal[j].HasTag(chess.Capture) {
						i = j
					}
				}
			case 3: // go back and forth
				if past := theirs.Moves(); step >= 4 && pick[step] > 5 {
					last := past[len(past)-2]
					for j := range legal {
						if legal[j].S1() == last.S2() && legal[j].S2() == last.S1() {
							i = j
						}
					}
				}
			}
			m, want := ours.pick(i), legal[i]
			san := string(ours.appendSAN(nil, m))
			text := chess.AlgebraicNotation{}.Encode(theirs.Position(), &want)
			if found, ok := ours.find(text); !ok || found != m {
				t.Fatalf("seed %d step %d: %s read as %v %v", seed, step, text, found, ok)
			}
			ours.play(m)
			if err := theirs.UnsafeMove(&want, nil); err != nil {
				t.Fatal(err)
			}
			if san += ours.checkSign(); san != text {
				t.Fatalf("seed %d step %d: %s, want %s", seed, step, san, text)
			}
			if ours.result != theirs.Outcome().String() {
				t.Fatalf("seed %d step %d: result %s, want %s by %v", seed, step, ours.result, theirs.Outcome(), theirs.Method())
			}
		}
		ends[theirs.Method()]++
	}
	t.Log(ends)
	if !testing.Short() {
		for _, m := range []chess.Method{chess.Checkmate, chess.Stalemate, chess.FivefoldRepetition, chess.SeventyFiveMoveRule, chess.InsufficientMaterial} {
			if ends[m] == 0 {
				t.Errorf("no game ended by %v", m)
			}
		}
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
		{"pinned en passant", "8/8/8/K2pP2r/8/8/8/7k w - d6 0 1", 2, nil},
	} {
		g := fromFEN(t, tc.fen)
		if k := carries(g.total); k != tc.bits {
			t.Errorf("%s: %d legal moves carry %d bits, want %d", tc.name, g.total, k, tc.bits)
		}
		var all []string
		for i := range g.total {
			all = append(all, g.pick(i).uci())
		}
		if !slices.IsSorted(all) {
			t.Errorf("%s: moves out of order: %v", tc.name, all)
		}
		for _, w := range tc.want {
			if !slices.Contains(all, w) {
				t.Errorf("%s: %s is missing", tc.name, w)
			}
		}
		if tc.name == "pinned en passant" && slices.Contains(all, "e5d6") {
			t.Error("en passant leaves the king in check")
		}
	}
}
