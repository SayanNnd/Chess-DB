// Package codec stores bytes in legal chess moves and reads them back.
package codec

import (
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/bits"
	"strconv"
	"strings"
)

const (
	magic        = "CDB1" // the value as it is
	magicDeflate = "CDB2" // the value compressed with DEFLATE
	magicSealed  = "CDB3" // nonce, then AES-256-GCM over a flag byte and the value, compressed if the flag is 1
	headerSize   = 16
	maxHalfMoves = 200

	// MaxCompressed is the largest value that gets compressed, and so the most
	// that decoding will ever expand to.
	MaxCompressed = 1 << 20

	KeySize = 32
)

var (
	ErrEncrypted = errors.New("the value is encrypted and needs a key")
	ErrWrongKey  = errors.New("the key does not fit, or the games were changed")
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
	BitOffset int
	Result    string
	PGN       string
	Moves     []Move
}

// carries returns how many bits a choice between n moves carries: the largest k
// with 2^k <= n.
func carries(n int) int { return bits.Len(uint(n)) - 1 }

// Packed is a value ready to become games: a header, then the stored bytes.
type Packed struct{ data []byte }

func pack(format string, stored []byte, sum uint32) Packed {
	data := make([]byte, 0, headerSize+len(stored))
	data = append(data, format...)
	data = binary.BigEndian.AppendUint64(data, uint64(len(stored)))
	data = binary.BigEndian.AppendUint32(data, sum)
	return Packed{append(data, stored...)}
}

// Bytes returns the value in its packed form, for keeping it elsewhere.
func (p Packed) Bytes() []byte { return p.data }

// Unpack takes the result of Bytes and checks what can be checked without a key.
func Unpack(data []byte) (Packed, error) {
	p := Packed{data}
	if len(data) < headerSize {
		return p, errors.New("truncated header")
	}
	if f := string(data[:4]); f != magic && f != magicDeflate && f != magicSealed {
		return p, errors.New("not a Chess-DB value")
	}
	if binary.BigEndian.Uint64(data[4:12]) != uint64(p.Size()) {
		return p, errors.New("truncated payload")
	}
	if string(data[:4]) == magicSealed && crc32.ChecksumIEEE(data[headerSize:]) != binary.BigEndian.Uint32(data[12:16]) {
		return p, errors.New("checksum mismatch")
	}
	return p, nil
}

// Compress returns the value as it is when compressing does not make it smaller.
func Compress(value []byte) (stored []byte, compressed bool) {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.BestCompression) // fails only for a bad level
	w.Write(value)
	w.Close()
	if b.Len() < len(value) {
		return b.Bytes(), true
	}
	return value, false
}

// Decompress undoes Compress, and refuses to expand to more than limit bytes.
func Decompress(stored []byte, limit int) ([]byte, error) {
	in := bytes.NewReader(stored)
	value, err := io.ReadAll(io.LimitReader(flate.NewReader(in), int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("decompress: %w", err)
	}
	if len(value) > limit {
		return nil, fmt.Errorf("compressed value expands to more than %d bytes", limit)
	}
	if in.Len() > 0 {
		return nil, errors.New("extra bytes after the compressed value")
	}
	return value, nil
}

func compress(value []byte) (stored []byte, compressed bool) {
	if len(value) > MaxCompressed {
		return value, false
	}
	return Compress(value)
}

// Pack compresses a value if that makes it smaller. The header checksum covers
// the original value.
func Pack(value []byte) Packed {
	stored, compressed := compress(value)
	format := magic
	if compressed {
		format = magicDeflate
	}
	return pack(format, stored, crc32.ChecksumIEEE(value))
}

func box(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("a key has %d bytes, not %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block) // puts the nonce first
}

// Seal compresses like Pack, then encrypts. The header checksum covers the
// encrypted bytes, so it says nothing about the value.
func Seal(value, key []byte) (Packed, error) {
	gcm, err := box(key)
	if err != nil {
		return Packed{}, err
	}
	stored, compressed := compress(value)
	plain := make([]byte, 1, 1+len(stored))
	if compressed {
		plain[0] = 1
	}
	sealed := gcm.Seal(nil, nil, append(plain, stored...), []byte(magicSealed))
	return pack(magicSealed, sealed, crc32.ChecksumIEEE(sealed)), nil
}

// Size is the number of bytes to store, without the header.
func (p Packed) Size() int { return len(p.data) - headerSize }

// Value returns the original bytes. Encrypted values need their key.
func (p Packed) Value(key []byte) ([]byte, error) {
	format, stored := string(p.data[:4]), p.data[headerSize:]
	sum := binary.BigEndian.Uint32(p.data[12:16])
	if format != magicSealed {
		value, err := stored, error(nil)
		if format == magicDeflate {
			if value, err = Decompress(stored, MaxCompressed); err != nil {
				return nil, err
			}
		}
		if crc32.ChecksumIEEE(value) != sum {
			return nil, errors.New("checksum mismatch")
		}
		return value, nil
	}
	if crc32.ChecksumIEEE(stored) != sum {
		return nil, errors.New("checksum mismatch")
	}
	if key == nil {
		return nil, ErrEncrypted
	}
	gcm, err := box(key)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nil, stored, []byte(magicSealed))
	if err != nil {
		return nil, ErrWrongKey
	}
	switch {
	case len(plain) > 0 && plain[0] == 0:
		return plain[1:], nil
	case len(plain) > 0 && plain[0] == 1:
		return Decompress(plain[1:], MaxCompressed)
	}
	return nil, errors.New("unknown encrypted content")
}

// Encode returns one PGN per game, in order.
func Encode(value []byte) []string { return Pack(value).Games("") }

// Games returns one PGN per game, in order. A label ends up in the Event tag.
func (p Packed) Games(label string) []string {
	event := "Chess-DB"
	if label != "" {
		event += " " + label
	}
	data := p.data
	var games []string
	var text []byte
	for next, total := 0, len(data)*8; next < total; {
		g := newGame()
		text = text[:0]
		for next < total && !g.finished() {
			index := 0
			for range carries(g.total) {
				index <<= 1
				if next < total {
					index |= int(data[next/8]>>(7-next%8)) & 1
				}
				next++
			}
			if g.halfMoves%2 == 0 {
				text = strconv.AppendInt(text, int64(g.halfMoves/2+1), 10)
				text = append(text, ". "...)
			}
			m := g.pick(index)
			text = g.appendSAN(text, m)
			g.play(m)
			text = append(append(text, g.checkSign()...), ' ')
		}
		games = append(games, fmt.Sprintf("[Event %q]\n[Site \"?\"]\n[Date \"????.??.??\"]\n[Round \"-\"]\n[White \"?\"]\n[Black \"?\"]\n[Result %q]\n\n%s%s",
			event, g.result, text, g.result))
	}
	return games
}

// Join puts games in one PGN file.
func Join(games []string) string { return strings.Join(games, "\n\n") + "\n" }

// Decode recovers the value, or fails without returning partial data.
func Decode(pgn string) ([]byte, error) { return DecodeWithKey(pgn, nil) }

// DecodeWithKey also reads encrypted values.
func DecodeWithKey(pgn string, key []byte) ([]byte, error) {
	p, err := Read(pgn)
	if err != nil {
		return nil, err
	}
	return p.Value(key)
}

// Trace validates the whole value and describes its games.
func Trace(pgn string, key []byte) ([]GameTrace, error) {
	games, err := Split(pgn)
	if err != nil {
		return nil, err
	}
	traces := make([]GameTrace, len(games))
	p, err := read(games, func(n, offset int, g *game, m move, bits string) {
		t := &traces[n]
		if len(t.Moves) == 0 {
			t.BitOffset = offset
		}
		san := g.appendSAN(nil, m)
		after := *g
		after.past = append([]position(nil), g.past...)
		after.play(m)
		t.Result = after.result
		t.Moves = append(t.Moves, Move{m.uci(), string(san) + after.checkSign(), g.total, bits})
	})
	if err != nil {
		return nil, err
	}
	if _, err := p.Value(key); err != nil {
		return nil, err
	}
	for i, g := range games {
		traces[i].PGN = g.pgn()
	}
	return traces, nil
}

// Read replays the games of one value. It checks everything that needs no key.
func Read(pgn string) (Packed, error) {
	games, err := Split(pgn)
	if err != nil {
		return Packed{}, err
	}
	return read(games, nil)
}

func read(games []Game, visit func(n, offset int, g *game, m move, bits string)) (p Packed, err error) {
	var data []byte
	total, lastBits := 0, 0
	for i := range games {
		if len(games[i].Moves) == 0 {
			return p, fmt.Errorf("game %d has no moves", i+1)
		}
		end, err := games[i].replay(func(g *game, m move) error {
			if g.finished() {
				return errors.New("comes after the end")
			}
			k, index := carries(g.total), g.index(m)
			if index >= 1<<k {
				return errors.New("carries no valid data")
			}
			if visit != nil {
				text := ""
				if k > 0 {
					text = fmt.Sprintf("%0*b", k, index)
				}
				visit(i, total, g, m, text)
			}
			for b := k - 1; b >= 0; b-- {
				if total%8 == 0 {
					data = append(data, 0)
				}
				data[total/8] |= byte(index>>b&1) << (7 - total%8)
				total++
			}
			lastBits = k
			return nil
		})
		if err != nil {
			return p, fmt.Errorf("game %d, %w", i+1, err)
		}
		if i < len(games)-1 && !end.finished() {
			return p, fmt.Errorf("game %d is truncated", i+1)
		}
	}

	if total < headerSize*8 {
		return p, errors.New("truncated header")
	}
	size := binary.BigEndian.Uint64(data[4:12])
	if size > uint64(total/8-headerSize) {
		return p, errors.New("truncated payload")
	}
	end := headerSize + int(size)
	if total-lastBits >= end*8 {
		return p, errors.New("extra moves or games after the payload")
	}
	for _, b := range data[end:] {
		if b != 0 {
			return p, errors.New("nonzero final padding")
		}
	}
	return Unpack(data[:end])
}
