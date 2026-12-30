package codec

import (
	"errors"
	"fmt"
	"strings"
)

// Game is one game of a PGN file. Its moves are as written, not yet checked.
type Game struct {
	Tags   map[string]string
	Moves  []string
	Result string
}

// Split reads the games of a PGN file without playing their moves. Comments,
// variations and move marks are left out. Text that is neither is an error, so
// that nothing gets lost silently.
func Split(pgn string) ([]Game, error) {
	rest := strings.TrimPrefix(pgn, "\ufeff")
	var games []Game
	for {
		rest = strings.TrimLeft(rest, " \t\r\n")
		if rest == "" {
			break
		}
		g := Game{Tags: map[string]string{}}
		var err error
		if rest, err = g.read(rest); err != nil {
			return nil, fmt.Errorf("game %d: %w", len(games)+1, err)
		}
		games = append(games, g)
	}
	if len(games) == 0 {
		return nil, errors.New("no games found")
	}
	return games, nil
}

func after(s, end, what string) (string, error) {
	i := strings.Index(s, end)
	if i < 0 {
		return "", errors.New("unfinished " + what)
	}
	return s[i+len(end):], nil
}

// read takes one game off the front of s and returns the rest.
func (g *Game) read(s string) (string, error) {
	depth := 0 // of variations
	var err error
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			return "", errors.New("missing result")
		}
		switch s[0] {
		case '[':
			if len(g.Moves) > 0 {
				return "", errors.New("missing result")
			}
			if s, err = g.readTag(s[1:]); err != nil {
				return "", err
			}
			continue
		case '{':
			if s, err = after(s, "}", "comment"); err != nil {
				return "", err
			}
			continue
		case ';':
			if s, err = after(s+"\n", "\n", "comment"); err != nil {
				return "", err
			}
			continue
		case '(':
			depth++
			s = s[1:]
			continue
		case ')':
			if depth--; depth < 0 {
				return "", errors.New(`unexpected ")"`)
			}
			s = s[1:]
			continue
		}
		end := strings.IndexAny(s, " \t\r\n{}();[]")
		if end < 0 {
			end = len(s)
		}
		word := s[:end]
		if end == 0 {
			return "", fmt.Errorf("unexpected text %q", s[:1])
		}
		s = s[end:]
		if word == "1-0" || word == "0-1" || word == "1/2-1/2" || word == "*" {
			if depth > 0 {
				return "", errors.New("unfinished variation")
			}
			g.Result = word
			return s, nil
		}
		if word[0] == '$' && len(word) > 1 && strings.Trim(word[1:], "0123456789") == "" {
			continue
		}
		// A move number may touch its move, as in "1.e4" or "1...e5".
		if number := strings.TrimLeft(word, "0123456789"); len(number) < len(word) && (number == "" || number[0] == '.') {
			if word = strings.TrimLeft(number, "."); word == "" {
				continue
			}
		}
		if c := word[0]; !(c >= 'a' && c <= 'h' || strings.IndexByte("NBRQKO0", c) >= 0) {
			return "", fmt.Errorf("unexpected text %q", word)
		}
		if depth == 0 {
			g.Moves = append(g.Moves, word)
		}
	}
}

func (g *Game) readTag(s string) (string, error) {
	bad := errors.New("malformed tag")
	name, rest, ok := strings.Cut(s, `"`)
	name = strings.TrimSpace(name)
	if !ok || name == "" || strings.ContainsAny(name, " \t\r\n[]") {
		return "", bad
	}
	var value strings.Builder
	for i := 0; i < len(rest); i++ {
		switch c := rest[i]; {
		case c == '\n':
			return "", bad
		case c == '\\' && i+1 < len(rest):
			i++
			value.WriteByte(rest[i])
		case c == '"':
			rest = strings.TrimLeft(rest[i+1:], " \t")
			if rest == "" || rest[0] != ']' {
				return "", bad
			}
			g.Tags[name] = value.String()
			return rest[1:], nil
		default:
			value.WriteByte(c)
		}
	}
	return "", bad
}

// replay plays the moves of a game, calling visit before each one.
func (g *Game) replay(visit func(b *game, m move) error) (*game, error) {
	if _, ok := g.Tags["FEN"]; ok {
		return nil, errors.New("does not start from the standard position")
	}
	b := newGame()
	for i, san := range g.Moves {
		m, ok := b.find(san)
		if !ok {
			return nil, fmt.Errorf("half-move %d: %s is not a legal move", i+1, san)
		}
		if visit != nil {
			if err := visit(b, m); err != nil {
				return nil, fmt.Errorf("half-move %d: %s %w", i+1, san, err)
			}
		}
		b.play(m)
	}
	return b, nil
}

// Parse reads a PGN file and plays every game, so all moves are legal.
func Parse(pgn string) ([]Game, error) {
	games, err := Split(pgn)
	if err != nil {
		return nil, err
	}
	for i := range games {
		if _, err := games[i].replay(nil); err != nil {
			return nil, fmt.Errorf("game %d: %w", i+1, err)
		}
	}
	return games, nil
}

// pgn writes the game out again, with its main moves only.
func (g *Game) pgn() string {
	var b strings.Builder
	for _, name := range []string{"Event", "Site", "Date", "Round", "White", "Black", "Result"} {
		if value, ok := g.Tags[name]; ok {
			value = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)
			fmt.Fprintf(&b, "[%s \"%s\"]\n", name, value)
		}
	}
	b.WriteByte('\n')
	for i, san := range g.Moves {
		if i%2 == 0 {
			fmt.Fprintf(&b, "%d. ", i/2+1)
		}
		b.WriteString(san + " ")
	}
	b.WriteString(g.Result)
	return b.String()
}
