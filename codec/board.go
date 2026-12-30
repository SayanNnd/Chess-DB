package codec

import "math/bits"

// A square is file*8 + rank, so counting up visits squares in the order of
// their names: a1, a2, ... h8. Walking the origin squares and then the target
// squares therefore lists moves sorted by UCI text without building any text.
type square = int

const none square = -1

const (
	pawn = iota
	knight
	bishop
	rook
	queen
	king
)

const (
	pieceLetters = "PNBRQK"
	promotions   = "bnqr" // in UCI order
	rank1        = 0x0101010101010101
	fileA        = 0xff
	darkSquares  = 0xaa55aa55aa55aa55
)

var promoted = [4]int{bishop, knight, queen, rook}

// Castling rights are kept as the king and rook squares that have not moved.
const (
	a1, e1, h1 = 0, 32, 56
	a8, e8, h8 = 7, 39, 63
)

type position struct {
	pieces [2][6]uint64
	castle uint64 // rook squares that may still castle
	ep     int8   // the square behind a pawn that just moved two, if a pawn could take it
	black  bool
}

type move struct {
	from, to square
	promo    int // index into promotions, or -1
}

// choices are the legal moves in a position.
type choices struct {
	from  [16]int8 // origin squares in order
	piece [16]int8
	to    [16]uint64
	n     int
	total int
	check bool
}

var (
	rays          [8][64]uint64 // the first four run towards higher squares
	knightSteps   [64]uint64
	kingSteps     [64]uint64
	pawnTakes     [2][64]uint64 // by the colour of the pawn
	crosses       [2][64]uint64 // squares in line on an empty board: diagonal, straight
	startPosition position
)

func init() {
	steps := func(sq square, list [][2]int, far bool) (set uint64) {
		for _, d := range list {
			for f, r := sq/8+d[0], sq%8+d[1]; f >= 0 && f < 8 && r >= 0 && r < 8; f, r = f+d[0], r+d[1] {
				set |= 1 << (f*8 + r)
				if !far {
					break
				}
			}
		}
		return set
	}
	directions := [][2]int{{0, 1}, {1, 0}, {1, 1}, {1, -1}, {0, -1}, {-1, 0}, {-1, -1}, {-1, 1}}
	for sq := range 64 {
		for i, d := range directions {
			rays[i][sq] = steps(sq, [][2]int{d}, true)
		}
		crosses[0][sq], crosses[1][sq] = slide(sq, 0, &diagonal), slide(sq, 0, &straight)
		kingSteps[sq] = steps(sq, directions, false)
		knightSteps[sq] = steps(sq, [][2]int{{1, 2}, {2, 1}, {2, -1}, {1, -2}, {-1, -2}, {-2, -1}, {-2, 1}, {-1, 2}}, false)
		pawnTakes[0][sq] = steps(sq, [][2]int{{-1, 1}, {1, 1}}, false)
		pawnTakes[1][sq] = steps(sq, [][2]int{{-1, -1}, {1, -1}}, false)
	}
	for side, home := range []uint64{rank1, rank1 << 7} {
		for f, piece := range []int{rook, knight, bishop, queen, king, bishop, knight, rook} {
			startPosition.pieces[side][piece] |= home & (fileA << (8 * f))
		}
	}
	startPosition.pieces[0][pawn], startPosition.pieces[1][pawn] = rank1<<1, rank1<<6
	startPosition.castle = 1<<a1 | 1<<h1 | 1<<a8 | 1<<h8
	startPosition.ep = int8(none)
}

func (p *position) side() int {
	if p.black {
		return 1
	}
	return 0
}

func (p *position) occupied(side int) uint64 {
	s := &p.pieces[side]
	return s[pawn] | s[knight] | s[bishop] | s[rook] | s[queen] | s[king]
}

// Directions 0, 1, 4 and 5 are straight, the others diagonal.
var straight, diagonal = [4]int{0, 1, 4, 5}, [4]int{2, 3, 6, 7}

func slide(sq square, all uint64, directions *[4]int) (set uint64) {
	for _, d := range directions {
		ray := rays[d][sq]
		if hit := ray & all; hit != 0 {
			first := bits.TrailingZeros64(hit)
			if d >= 4 {
				first = 63 - bits.LeadingZeros64(hit)
			}
			ray &^= rays[d][first]
		}
		set |= ray
	}
	return set
}

func attacks(piece int, sq square, all uint64) uint64 {
	switch piece {
	case knight:
		return knightSteps[sq]
	case bishop:
		return slide(sq, all, &diagonal)
	case rook:
		return slide(sq, all, &straight)
	case queen:
		return slide(sq, all, &diagonal) | slide(sq, all, &straight)
	}
	return kingSteps[sq]
}

// attackers returns the pieces of a side that attack a square.
func (p *position) attackers(sq square, side int, all uint64) uint64 {
	s := &p.pieces[side]
	found := pawnTakes[1-side][sq]&s[pawn] | knightSteps[sq]&s[knight] | kingSteps[sq]&s[king]
	// Most squares have no such piece in line, so check before sliding.
	if far := s[bishop] | s[queen]; far&crosses[0][sq] != 0 {
		found |= far & slide(sq, all, &diagonal)
	}
	if far := s[rook] | s[queen]; far&crosses[1][sq] != 0 {
		found |= far & slide(sq, all, &straight)
	}
	return found
}

// between returns the squares between two aligned squares and the second one.
func between(from, to square) uint64 {
	for d := range rays {
		if rays[d][from]&(1<<to) != 0 {
			return rays[d][from] &^ rays[d][to]
		}
	}
	return 1 << to
}

// moves lists the legal moves.
func (p *position) moves(c *choices) {
	me := p.side()
	mine, theirs := p.occupied(me), p.occupied(1-me)
	all := mine | theirs
	kingAt := bits.TrailingZeros64(p.pieces[me][king])
	checkers := p.attackers(kingAt, 1-me, all)
	c.n, c.total, c.check = 0, 0, checkers != 0

	// Where a move answers a check: anywhere, onto the line, or nowhere.
	answer := ^uint64(0)
	if checkers != 0 {
		answer = 0
		if checkers&(checkers-1) == 0 {
			answer = between(kingAt, bits.TrailingZeros64(checkers))
		}
	}
	var pinned uint64
	enemy := &p.pieces[1-me]
	var snipers uint64
	if far := enemy[bishop] | enemy[queen]; far&crosses[0][kingAt] != 0 {
		snipers = far & slide(kingAt, theirs, &diagonal)
	}
	if far := enemy[rook] | enemy[queen]; far&crosses[1][kingAt] != 0 {
		snipers |= far & slide(kingAt, theirs, &straight)
	}
	for s := snipers; s != 0; s &= s - 1 {
		line := between(kingAt, bits.TrailingZeros64(s))
		if block := line & mine; block != 0 && block&(block-1) == 0 {
			pinned |= block
		}
	}

	for left := mine; left != 0; left &= left - 1 {
		from := bits.TrailingZeros64(left)
		bit := left & -left
		piece := pawn
		for p.pieces[me][piece]&bit == 0 {
			piece++
		}
		var to uint64
		switch piece {
		case pawn:
			ahead, start := bit<<1, uint64(rank1<<1)
			if p.black {
				ahead, start = bit>>1, rank1<<6
			}
			to = ahead &^ all
			if to != 0 && bit&start != 0 {
				if p.black {
					to |= ahead >> 1 &^ all
				} else {
					to |= ahead << 1 &^ all
				}
			}
			to |= pawnTakes[me][from] & theirs
			to &= answer
			if p.ep >= 0 && pawnTakes[me][from]&(1<<p.ep) != 0 {
				taken := square(p.ep) - 1
				if p.black {
					taken = square(p.ep) + 1
				}
				// Taking en passant empties two squares, so test the result.
				after := all&^bit&^(1<<taken) | 1<<p.ep
				if p.attackers(kingAt, 1-me, after)&^(1<<taken) == 0 {
					to |= 1 << p.ep
				}
			}
		case king:
			for t := kingSteps[from] &^ mine; t != 0; t &= t - 1 {
				if p.attackers(bits.TrailingZeros64(t), 1-me, all&^bit) == 0 {
					to |= t & -t
				}
			}
			if checkers == 0 {
				home := 0
				if p.black {
					home = 7
				}
				if p.castle&(1<<(h1+home)) != 0 && all&(0x0101<<(40+home)) == 0 &&
					p.attackers(40+home, 1-me, all) == 0 && p.attackers(48+home, 1-me, all) == 0 {
					to |= 1 << (48 + home)
				}
				if p.castle&(1<<(a1+home)) != 0 && all&(0x010101<<(8+home)) == 0 &&
					p.attackers(24+home, 1-me, all) == 0 && p.attackers(16+home, 1-me, all) == 0 {
					to |= 1 << (16 + home)
				}
			}
		default:
			to = attacks(piece, from, all) &^ mine & answer
		}
		if pinned&bit != 0 {
			to &= p.line(kingAt, from)
		}
		if to == 0 {
			continue
		}
		c.from[c.n], c.piece[c.n], c.to[c.n] = int8(from), int8(piece), to
		c.n++
		c.total += count(piece, to)
	}
}

// line returns the ray from a square through another.
func (p *position) line(from, through square) uint64 {
	for d := range rays {
		if rays[d][from]&(1<<through) != 0 {
			return rays[d][from]
		}
	}
	return 0
}

// count returns the number of moves to a set of squares. A pawn reaching the
// last rank has four.
func count(piece int, to uint64) int {
	n := bits.OnesCount64(to)
	if piece == pawn {
		n += 3 * bits.OnesCount64(to&(rank1|rank1<<7))
	}
	return n
}

// pick returns the move at an index.
func (c *choices) pick(index int) move {
	i := 0
	for ; ; i++ {
		n := count(int(c.piece[i]), c.to[i])
		if index < n {
			break
		}
		index -= n
	}
	from := square(c.from[i])
	for to := c.to[i]; ; to &= to - 1 {
		sq := bits.TrailingZeros64(to)
		n := count(int(c.piece[i]), to&-to)
		if index < n {
			if n == 1 {
				index = -1
			}
			return move{from, sq, index}
		}
		index -= n
	}
}

// index returns the place of a legal move, the inverse of pick.
func (c *choices) index(m move) int {
	n := 0
	for i := range c.n {
		if square(c.from[i]) == m.from {
			return n + count(int(c.piece[i]), c.to[i]&(1<<m.to-1)) + max(m.promo, 0)
		}
		n += count(int(c.piece[i]), c.to[i])
	}
	return -1
}

func (p *position) pieceAt(side int, sq square) int {
	for piece, set := range p.pieces[side] {
		if set&(1<<sq) != 0 {
			return piece
		}
	}
	return -1
}

// play makes a legal move and reports whether it can never be undone.
func (p *position) play(m move) (final bool) {
	me := p.side()
	piece := p.pieceAt(me, m.from)
	from, to := uint64(1)<<m.from, uint64(1)<<m.to
	p.pieces[me][piece] &^= from
	if m.promo >= 0 {
		p.pieces[me][promoted[m.promo]] |= to
	} else {
		p.pieces[me][piece] |= to
	}
	if taken := p.pieceAt(1-me, m.to); taken >= 0 {
		p.pieces[1-me][taken] &^= to
		final = true
	}
	ep := p.ep
	p.ep = int8(none)
	p.castle &^= from | to
	switch piece {
	case pawn:
		final = true
		behind := m.to - 1
		if p.black {
			behind = m.to + 1
		}
		if m.to == square(ep) {
			p.pieces[1-me][pawn] &^= 1 << behind
		}
		if d := m.to - m.from; (d == 2 || d == -2) && pawnTakes[me][behind]&p.pieces[1-me][pawn] != 0 {
			p.ep = int8(behind)
		}
	case king:
		home := uint64(1<<a1 | 1<<h1)
		if p.black {
			home <<= 7
		}
		p.castle &^= home
		switch m.to - m.from {
		case 16:
			p.pieces[me][rook] ^= 1<<(m.to+8) | 1<<(m.to-8)
		case -16:
			p.pieces[me][rook] ^= 1<<(m.to-16) | 1<<(m.to+8)
		}
	}
	p.black = !p.black
	return final
}

// bareKings reports whether neither side could ever give mate.
func (p *position) bareKings() bool {
	w, b := &p.pieces[0], &p.pieces[1]
	if w[pawn]|b[pawn]|w[rook]|b[rook]|w[queen]|b[queen] != 0 {
		return false
	}
	knights, bishops := bits.OnesCount64(w[knight]|b[knight]), w[bishop]|b[bishop]
	return knights == 0 && (bishops&darkSquares == 0 || bishops&^darkSquares == 0) || knights == 1 && bishops == 0
}

// game is one game in progress, with its legal moves ready.
type game struct {
	position
	choices
	past      []position // since the last move that cannot be undone
	halfMoves int
	quiet     int // half-moves since a capture or pawn move
	result    string
	mate      bool
}

func newGame() *game {
	g := &game{position: startPosition, result: "*"}
	g.moves(&g.choices)
	return g
}

func (g *game) over() bool { return g.result != "*" }

// finished reports whether a stored game ends here.
func (g *game) finished() bool { return g.over() || g.halfMoves >= maxHalfMoves }

func (g *game) play(m move) {
	before := g.position
	g.halfMoves++
	g.quiet++
	if g.position.play(m) {
		g.past, g.quiet = g.past[:0], 0
	} else {
		g.past = append(g.past, before)
	}
	g.moves(&g.choices)
	switch {
	case g.total == 0 && g.check:
		g.mate = true
		g.result = "1-0"
		if !g.black {
			g.result = "0-1"
		}
	case g.total == 0, g.quiet >= 150, g.bareKings(), g.repeated():
		g.result = "1/2-1/2"
	default:
		g.result = "*"
	}
}

// repeated reports whether the position is on the board for the fifth time.
func (g *game) repeated() bool {
	n := 1
	for i := len(g.past) - 2; i >= 0; i -= 2 {
		if g.past[i] == g.position {
			n++
		}
	}
	return n >= 5
}

func appendSquare(b []byte, sq square) []byte { return append(b, 'a'+byte(sq/8), '1'+byte(sq%8)) }

func (m move) uci() string {
	b := appendSquare(appendSquare(nil, m.from), m.to)
	if m.promo >= 0 {
		b = append(b, promotions[m.promo])
	}
	return string(b)
}

// appendSAN writes a legal move without the sign for check or mate, which
// check writes once the move is played.
func (g *game) appendSAN(b []byte, m move) []byte {
	me := g.side()
	piece := g.pieceAt(me, m.from)
	if piece == king && (m.to-m.from == 16 || m.to-m.from == -16) {
		if m.to > m.from {
			return append(b, "O-O"...)
		}
		return append(b, "O-O-O"...)
	}
	takes := g.occupied(1-me)&(1<<m.to) != 0
	if piece == pawn {
		if m.from/8 != m.to/8 {
			takes = true
			b = append(b, 'a'+byte(m.from/8))
		}
	} else {
		b = append(b, pieceLetters[piece])
		var other, sameFile, sameRank bool
		for i := range g.n {
			if from := square(g.choices.from[i]); int(g.piece[i]) == piece && from != m.from && g.to[i]&(1<<m.to) != 0 {
				other = true
				sameFile = sameFile || from/8 == m.from/8
				sameRank = sameRank || from%8 == m.from%8
			}
		}
		if sameRank || other && !sameFile {
			b = append(b, 'a'+byte(m.from/8))
		}
		if sameFile {
			b = append(b, '1'+byte(m.from%8))
		}
	}
	if takes {
		b = append(b, 'x')
	}
	b = appendSquare(b, m.to)
	if m.promo >= 0 {
		b = append(b, '=', promotions[m.promo]-'a'+'A')
	}
	return b
}

func (g *game) checkSign() string {
	switch {
	case g.mate:
		return "#"
	case g.check:
		return "+"
	}
	return ""
}

// find returns the legal move that a SAN text names.
func (g *game) find(san string) (move, bool) {
	for len(san) > 0 {
		if c := san[len(san)-1]; c != '+' && c != '#' && c != '!' && c != '?' {
			break
		}
		san = san[:len(san)-1]
	}
	if san == "O-O" || san == "0-0" || san == "O-O-O" || san == "0-0-0" {
		from := square(e1)
		if g.black {
			from = e8
		}
		m := move{from, from + 16, -1}
		if len(san) == 5 {
			m.to = from - 16
		}
		return m, g.pieceAt(g.side(), from) == king && g.legal(from, m.to)
	}
	piece := pawn
	if len(san) > 0 && san[0] >= 'A' && san[0] <= 'Z' {
		for piece = king; piece > pawn && pieceLetters[piece] != san[0]; piece-- {
		}
		if piece == pawn {
			return move{}, false
		}
		san = san[1:]
	}
	promo := -1
	if n := len(san); piece == pawn && n > 2 && san[n-1] >= 'A' && san[n-1] <= 'Z' {
		for i := range promotions {
			if promotions[i]-'a'+'A' == san[n-1] {
				promo = i
			}
		}
		if promo < 0 {
			return move{}, false
		}
		san = san[:n-1]
		if san[len(san)-1] == '=' {
			san = san[:len(san)-1]
		}
	}
	n := len(san)
	if n < 2 || san[n-2] < 'a' || san[n-2] > 'h' || san[n-1] < '1' || san[n-1] > '8' {
		return move{}, false
	}
	to := square(san[n-2]-'a')*8 + square(san[n-1]-'1')
	if last := to%8 == 0 || to%8 == 7; piece == pawn && last != (promo >= 0) {
		return move{}, false
	}
	san = san[:n-2]
	if n := len(san); n > 0 && san[n-1] == 'x' {
		san = san[:n-1]
	}
	origins := ^uint64(0)
	if len(san) > 0 && san[0] >= 'a' && san[0] <= 'h' {
		origins &= fileA << (8 * (san[0] - 'a'))
		san = san[1:]
	}
	if len(san) > 0 && san[0] >= '1' && san[0] <= '8' {
		origins &= rank1 << (san[0] - '1')
		san = san[1:]
	}
	if san != "" {
		return move{}, false
	}
	found := none
	for i := range g.n {
		if int(g.piece[i]) != piece || g.to[i]&(1<<to) == 0 || origins&(1<<g.choices.from[i]) == 0 {
			continue
		}
		if found != none {
			return move{}, false // more than one piece fits
		}
		found = square(g.choices.from[i])
	}
	return move{found, to, promo}, found != none
}

func (g *game) legal(from, to square) bool {
	for i := range g.n {
		if square(g.choices.from[i]) == from {
			return g.to[i]&(1<<to) != 0
		}
	}
	return false
}
