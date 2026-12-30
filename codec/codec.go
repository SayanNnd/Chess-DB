// Package codec stores bytes in legal chess moves and reads them back.
package codec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/bits"
	"slices"
	"strings"
	"unicode"

	"github.com/corentings/chess/v2"
)

const (
	magic        = "CDB1"
	headerSize   = 16
	maxHalfMoves = 200
)

// Move describes one half-move and the bits it carries.
type Move struct {
	UCI   string `json:"uci"`
	SAN   string `json:"san"`
	Legal int    `json:"legal"`
	Bits  string `json:"bits"`
}

// GameTrace is one decoded game, with its place in the value's bitstream.
type GameTrace struct {
	Games     int
	BitOffset int
	Result    string
	PGN       string
	Moves     []Move
}

type candidate struct {
	uci  string
	move chess.Move
}

// candidates returns the legal moves in UCI order and how many bits a choice carries.
func candidates(pos *chess.Position) ([]candidate, int) {
	legal := pos.ValidMoves()
	list := make([]candidate, len(legal))
	for i, m := range legal {
		list[i] = candidate{m.String(), m}
	}
	slices.SortFunc(list, func(a, b candidate) int { return strings.Compare(a.uci, b.uci) })
	return list, bits.Len(uint(len(list))) - 1
}

func finished(g *chess.Game, halfMoves int) bool {
	return halfMoves >= maxHalfMoves || g.Outcome() != chess.NoOutcome
}

// Encode returns one PGN per game, in order.
func Encode(payload []byte) ([]string, error) {
	data := make([]byte, 0, headerSize+len(payload))
	data = append(data, magic...)
	data = binary.BigEndian.AppendUint64(data, uint64(len(payload)))
	data = binary.BigEndian.AppendUint32(data, crc32.ChecksumIEEE(payload))
	data = append(data, payload...)

	var games []string
	for next, total := 0, len(data)*8; next < total; {
		g := chess.NewGame()
		for n := 0; next < total && !finished(g, n); n++ {
			list, k := candidates(g.Position())
			index := 0
			for range k {
				index <<= 1
				if next < total {
					index |= int(data[next/8]>>(7-next%8)) & 1
				}
				next++
			}
			if err := g.UnsafeMove(&list[index].move, nil); err != nil {
				return nil, fmt.Errorf("play %s: %w", list[index].uci, err)
			}
		}
		for _, tag := range [][2]string{
			{"Event", "Chess-DB"}, {"Site", "?"}, {"Date", "????.??.??"}, {"Round", "-"},
			{"White", "?"}, {"Black", "?"}, {"Result", g.Outcome().String()},
		} {
			g.AddTagPair(tag[0], tag[1])
		}
		games = append(games, g.String())
	}
	return games, nil
}

// Join puts games in one PGN file.
func Join(games []string) string { return strings.Join(games, "\n\n") + "\n" }

// Decode recovers the payload, or fails without returning partial data.
func Decode(pgn string) ([]byte, error) { return decode(pgn, nil) }

// Trace validates the whole value and describes its nth game, counting from 1.
func Trace(pgn string, n int) (*GameTrace, error) {
	t := &GameTrace{}
	var traced *chess.Game
	_, err := decode(pgn, func(game, offset int, g *chess.Game, c candidate, legal int, moveBits string) {
		t.Games = game
		if game != n {
			return
		}
		if traced == nil {
			traced, t.BitOffset = g, offset
		}
		san := chess.AlgebraicNotation{}.Encode(g.Position(), &c.move)
		t.Moves = append(t.Moves, Move{c.uci, san, legal, moveBits})
	})
	if err != nil {
		return nil, err
	}
	if traced == nil {
		return nil, fmt.Errorf("no game %d", n)
	}
	t.PGN = traced.String()
	t.Result = traced.Outcome().String()
	return t, nil
}

type visitor func(game, offset int, g *chess.Game, c candidate, legal int, moveBits string)

func decode(pgn string, visit visitor) ([]byte, error) {
	games, err := Parse(pgn)
	if err != nil {
		return nil, err
	}
	var data []byte
	total, lastBits := 0, 0
	complete := true
	for i, parsed := range games {
		if !complete {
			return nil, fmt.Errorf("game %d is truncated", i)
		}
		g := chess.NewGame()
		moves := parsed.Moves()
		if len(moves) == 0 {
			return nil, fmt.Errorf("game %d has no moves", i+1)
		}
		for n, m := range moves {
			if finished(g, n) {
				return nil, fmt.Errorf("game %d has extra moves", i+1)
			}
			list, k := candidates(g.Position())
			uci := m.String()
			index := slices.IndexFunc(list, func(c candidate) bool { return c.uci == uci })
			if index < 0 || index >= 1<<k {
				return nil, fmt.Errorf("game %d, half-move %d: %s carries no valid data", i+1, n+1, uci)
			}
			if visit != nil {
				moveBits := ""
				if k > 0 {
					moveBits = fmt.Sprintf("%0*b", k, index)
				}
				visit(i+1, total, g, list[index], len(list), moveBits)
			}
			for b := k - 1; b >= 0; b-- {
				if total%8 == 0 {
					data = append(data, 0)
				}
				data[total/8] |= byte(index>>b&1) << (7 - total%8)
				total++
			}
			lastBits = k
			if err := g.UnsafeMove(&list[index].move, nil); err != nil {
				return nil, fmt.Errorf("game %d, half-move %d: %w", i+1, n+1, err)
			}
		}
		complete = finished(g, len(moves))
	}

	if total < headerSize*8 {
		return nil, errors.New("truncated header")
	}
	if string(data[:4]) != magic {
		return nil, errors.New("not a Chess-DB value")
	}
	size := binary.BigEndian.Uint64(data[4:12])
	if size > uint64(total/8-headerSize) {
		return nil, errors.New("truncated payload")
	}
	end := headerSize + int(size)
	if total-lastBits >= end*8 {
		return nil, errors.New("extra moves or games after the payload")
	}
	for _, b := range data[end:] {
		if b != 0 {
			return nil, errors.New("nonzero final padding")
		}
	}
	payload := data[headerSize:end]
	if crc32.ChecksumIEEE(payload) != binary.BigEndian.Uint32(data[12:16]) {
		return nil, errors.New("checksum mismatch")
	}
	return payload, nil
}

// Parse reads every game in a PGN file. The library skips text it does not
// understand, so Parse rejects what would otherwise be lost silently.
func Parse(pgn string) ([]*chess.Game, error) {
	pgn = strings.TrimPrefix(pgn, "\ufeff")
	scanner := chess.NewScanner(strings.NewReader(pgn), chess.WithScannerBufferSize(len(pgn)+1))
	var games []*chess.Game
	scanned := 0
	for scanner.HasNext() {
		n := len(games) + 1
		raw, err := scanner.ScanGame()
		if err != nil {
			return nil, fmt.Errorf("game %d: %w", n, err)
		}
		scanned += visibleLen(raw.Raw)
		tokens, err := chess.TokenizeGame(raw)
		if err != nil {
			return nil, fmt.Errorf("game %d: %w", n, err)
		}
		if tokens, err = checkTokens(tokens); err != nil {
			return nil, fmt.Errorf("game %d: %w", n, err)
		}
		g, err := chess.NewParser(tokens).Parse()
		if err != nil {
			return nil, fmt.Errorf("game %d: %w", n, err)
		}
		if g.GetRootMove().Position().String() != chess.StartingPosition().String() {
			return nil, fmt.Errorf("game %d does not start from the standard position", n)
		}
		games = append(games, g)
	}
	if err := scanner.LastError(); err != nil {
		return nil, err
	}
	if len(games) == 0 {
		return nil, errors.New("no games found")
	}
	if scanned != visibleLen(pgn) {
		return nil, errors.New("unexpected text outside games")
	}
	return games, nil
}

// checkTokens requires clean movetext ending in one result.
func checkTokens(tokens []chess.Token) ([]chess.Token, error) {
	for i, t := range tokens {
		end := i + 1
		// The library lexes a draw as the three tokens "1", "/" and "2-1/2".
		if t.Type == chess.MoveNumber && len(tokens) > i+2 && t.Value+tokens[i+1].Value+tokens[i+2].Value == "1/2-1/2" {
			t = chess.Token{Type: chess.RESULT, Value: "1/2-1/2"}
			end = i + 3
		}
		switch {
		case t.Error != nil:
			return nil, t.Error
		case t.Type == chess.Undefined, t.Type == chess.MoveNumber && strings.Trim(t.Value, "0123456789") != "":
			return nil, fmt.Errorf("unexpected text %q", t.Value)
		case t.Type == chess.RESULT:
			for _, extra := range tokens[end:] {
				if extra.Type != chess.EOF {
					return nil, fmt.Errorf("unexpected text %q after the result", extra.Value)
				}
			}
			return append(tokens[:i:i], t), nil
		}
	}
	return nil, errors.New("missing result")
}

func visibleLen(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}
