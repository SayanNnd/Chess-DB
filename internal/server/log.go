package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/SayanNnd/Chess-DB/codec"
	"github.com/SayanNnd/Chess-DB/internal/memdb"
)

// The log of a storage is a chain of commits. Replaying it gives the state.
// docs/plan.md describes the bytes.

const (
	kindCreate  = 'c'
	kindSQL     = 's'
	kindFile    = 'f'
	kindDelete  = 'd'
	maxNote     = 120
	blockBytes  = 5400 // of content, which fits in the games of one study
	blockGames  = studyChapters - 1
	logHeader   = 1 + 4 + 4 + 2 + 2
	maxRawBytes = 8 << 20 // one commit, expanded
)

type digest = [sha256.Size]byte

type commit struct {
	Seq     uint32    `json:"commit"`
	Kind    string    `json:"kind"`
	Time    time.Time `json:"time"`
	Note    string    `json:"note"` // the start of the SQL text, or a file name
	Restore uint32    `json:"restores,omitempty"`
	Games   int       `json:"games"`
	Bytes   int       `json:"bytes"` // as stored in blocks

	hash   digest
	packed []byte // for going back in time; empty for commits that are not SQL
}

type file struct {
	Name string    `json:"name"`
	Type string    `json:"type"`
	Size int       `json:"size"`
	Time time.Time `json:"time"`
	Hash string    `json:"sha256"`

	id      string   // 16 hex digits
	studies []string // of each block
}

// state is never changed once it is visible.
type state struct {
	name    string
	created time.Time
	image   []byte // the SQLite database, empty at first
	files   map[string]file
	history []commit
}

func (st *state) clone() *state {
	next := *st
	next.image, next.files, next.history = bytes.Clone(st.image), maps.Clone(st.files), slices.Clip(st.history)
	return &next
}

func (st *state) file(name string) *file {
	if f, ok := st.files[name]; ok {
		return &f
	}
	return nil
}

func (st *state) head() (seq uint32, hash digest) {
	if len(st.history) == 0 {
		return 0, digest{}
	}
	last := st.history[len(st.history)-1]
	return last.Seq, last.hash
}

func (st *state) sizes() (db, logged, files int64) {
	for _, c := range st.history {
		logged += int64(c.Bytes)
	}
	for _, f := range st.files {
		files += int64(f.Size)
	}
	return int64(len(st.image)), logged, files
}

// ---- Commit bytes ----

func putString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

var errDamaged = errors.New("a commit is damaged")

// reader reads fields until one does not fit, and then only zero values.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		n = 0
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) number(bytes uint64) (n uint64) {
	for _, b := range r.take(bytes) {
		n = n<<8 | uint64(b)
	}
	return n
}

func (r *reader) varint() uint64 {
	n, size := binary.Uvarint(r.b)
	if size <= 0 {
		r.bad = true
		return 0
	}
	r.b = r.b[size:]
	return n
}

func (r *reader) string() string { return string(r.take(r.varint())) }

func newCommit(kind byte, seq uint32, at time.Time, previous digest, body []byte) []byte {
	raw := binary.BigEndian.AppendUint32([]byte{kind}, seq)
	raw = binary.BigEndian.AppendUint64(raw, uint64(at.UnixMilli()))
	raw = append(raw, previous[:8]...)
	return append(raw, body...)
}

func createBody(name string) []byte { return putString(nil, name) }

func fileBody(f file) []byte {
	b := putString(nil, f.Name)
	b = putString(b, f.Type)
	b = binary.AppendUvarint(b, uint64(f.Size))
	sum, _ := hex.DecodeString(f.Hash)
	id, _ := hex.DecodeString(f.id)
	b = append(append(b, sum...), id...)
	b = binary.AppendUvarint(b, uint64(len(f.studies)))
	return append(b, strings.Join(f.studies, "")...)
}

// sqlBody describes the way from one database image to another.
func sqlBody(before, after []byte, restore uint32, note string) []byte {
	if len(note) > maxNote {
		note = strings.ToValidUTF8(note[:maxNote], "")
	}
	sum := sha256.Sum256(after)
	b := binary.BigEndian.AppendUint32(sum[:8:8], restore)
	b = putString(b, note)
	b = binary.BigEndian.AppendUint32(b, uint32(len(after)))
	var old, page [memdb.PageSize]byte
	for at := 0; at < len(after); at += len(page) {
		now := after[at : at+len(page)]
		clear(old[:])
		if at < len(before) {
			copy(old[:], before[at:])
		}
		if bytes.Equal(old[:], now) && at < len(before) {
			continue
		}
		for i := range page {
			page[i] = old[i] ^ now[i]
		}
		b = binary.BigEndian.AppendUint32(b, uint32(at/len(page)))
		b = append(b, page[:]...)
	}
	return b
}

// apply runs one commit on the state. Writing and recovery share it.
func (st *state) apply(packed []byte, verify bool) (added, replaced *file, err error) {
	raw, err := expand(packed)
	if err != nil {
		return nil, nil, err
	}
	r := &reader{b: raw}
	c := commit{Kind: string(r.take(1)), Seq: uint32(r.number(4)), Time: time.UnixMilli(int64(r.number(8))).UTC(), hash: sha256.Sum256(raw)}
	seq, previous := st.head()
	if link := r.take(8); r.bad || c.Seq != seq+1 || !bytes.Equal(link, previous[:8]) {
		return nil, nil, errDamaged
	}
	switch c.Kind {
	case string(rune(kindCreate)):
		st.name, st.created = r.string(), c.Time
		c.Note = st.name
	case string(rune(kindFile)):
		if added, err = readFile(r, c.Time); err != nil {
			return nil, nil, err
		}
		c.Note, replaced = added.Name, st.file(added.Name)
		st.files[added.Name] = *added
	case string(rune(kindDelete)):
		c.Note = r.string()
		replaced = st.file(c.Note)
		delete(st.files, c.Note)
	case string(rune(kindSQL)):
		sum := r.take(8)
		c.Restore, c.Note = uint32(r.number(4)), r.string()
		c.packed = packed
		if st.image, err = readPages(r, st.image); err != nil {
			return nil, nil, err
		}
		if verify {
			if now := sha256.Sum256(st.image); !bytes.Equal(now[:8], sum) {
				return nil, nil, errDamaged
			}
		}
	default:
		return nil, nil, errors.New("a commit is of a kind that only a newer Chess-DB knows")
	}
	if r.bad || len(r.b) > 0 {
		return nil, nil, errDamaged
	}
	st.history = append(st.history, c)
	return added, replaced, nil
}

func readFile(r *reader, at time.Time) (*file, error) {
	f := &file{Name: r.string(), Type: r.string(), Size: int(r.varint()), Time: at}
	f.Hash, f.id = hex.EncodeToString(r.take(32)), hex.EncodeToString(r.take(8))
	studies := string(r.take(8 * min(r.varint(), 1<<16)))
	for ; len(studies) >= 8; studies = studies[8:] {
		if !lichessID.MatchString(studies[:8]) {
			return nil, errDamaged
		}
		f.studies = append(f.studies, studies[:8])
	}
	if r.bad || f.Size < 0 || f.Size > MaxFileBytes || !validName(f.Name) {
		return nil, errDamaged
	}
	return f, nil
}

func readPages(r *reader, image []byte) ([]byte, error) {
	size := int(r.number(4))
	if size > maxDatabaseBytes || size%memdb.PageSize != 0 {
		return nil, errDamaged
	}
	if size <= len(image) {
		image = image[:size]
	} else {
		image = append(image, make([]byte, size-len(image))...)
	}
	for len(r.b) > 0 {
		at := int(r.number(4)) * memdb.PageSize
		page := r.take(memdb.PageSize)
		if r.bad || at >= size {
			return nil, errDamaged
		}
		for i, b := range page {
			image[at+i] ^= b
		}
	}
	return image, nil
}

func pack(raw []byte) []byte {
	stored, compressed := codec.Compress(raw)
	if compressed {
		return append([]byte{1}, stored...)
	}
	return append([]byte{0}, stored...)
}

func expand(packed []byte) ([]byte, error) {
	if len(packed) == 0 || packed[0] > 1 {
		return nil, errDamaged
	}
	if packed[0] == 0 {
		return packed[1:], nil
	}
	return codec.Decompress(packed[1:], maxRawBytes)
}

// ---- Blocks ----

// block is a piece of data as the games of one study.
type block struct {
	id     string
	packed codec.Packed
	games  []string
}

func sealBlock(key, content []byte, id string) (block, error) {
	// How many games the same number of bytes takes varies with the moves. With
	// another nonce it comes out differently.
	for range 200 {
		p, err := codec.Seal(content, key)
		if err != nil {
			return block{}, err
		}
		if games := p.Games(id); len(games) <= blockGames {
			return block{id, p, games}, nil
		}
	}
	return block{}, errors.New("a block does not fit in one study")
}

// parallel calls do for 0 to n-1, on all processors.
func parallel(n int, do func(i int)) {
	var next atomic.Int64
	var all sync.WaitGroup
	for range min(n, runtime.GOMAXPROCS(0)) {
		all.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				do(i)
			}
		})
	}
	all.Wait()
}

// logBlocks cuts a packed commit into blocks with random IDs.
func logBlocks(st *storage, seq uint32, packed []byte) ([]block, error) {
	name := make([]byte, 4)
	rand.Read(name)
	const room = blockBytes - logHeader
	parts := (len(packed) + room - 1) / room
	var blocks []block
	for part := range parts {
		content := append([]byte{1}, name...)
		content = binary.BigEndian.AppendUint32(content, seq)
		content = binary.BigEndian.AppendUint16(content, uint16(part))
		content = binary.BigEndian.AppendUint16(content, uint16(parts))
		content = append(content, packed[part*room:min(len(packed), (part+1)*room)]...)
		id := make([]byte, 8)
		rand.Read(id)
		b, err := sealBlock(st.key, content, st.id+hex.EncodeToString(id))
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, nil
}

func countGames(blocks []block) (n int) {
	for _, b := range blocks {
		n += len(b.games)
	}
	return n
}

func countBytes(blocks []block) (n int) {
	for _, b := range blocks {
		n += b.packed.Size()
	}
	return n
}

// byBlock groups the chapters that this app made by their block.
func byBlock(chapters []chapter) (order []string, games map[string][]chapter) {
	games = map[string][]chapter{}
	for _, c := range chapters {
		if c.block == "" {
			continue
		}
		if games[c.block] == nil {
			order = append(order, c.block)
		}
		games[c.block] = append(games[c.block], c)
	}
	return order, games
}

func joinPGN(chapters []chapter) string {
	games := make([]string, len(chapters))
	for i, c := range chapters {
		games[i] = c.pgn
	}
	return codec.Join(games)
}

// place uploads a block, reads it back and compares every byte. The block is
// in the index before it is on Lichess, so nothing is ever left there unknown.
// It stays unconfirmed until the caller confirms it. The caller holds the account.
func (s *Store) place(ctx context.Context, a account, storage, kind string, b block, seq uint32, big bool) (study string, err error) {
	n := len(b.games)
	for {
		created := 0
		err := s.db.QueryRowContext(ctx, `SELECT id FROM studies WHERE account = $1 AND kind = $2 AND chapters + $3 <= $4
			AND (storage = $5 OR storage IS NULL) ORDER BY storage IS NULL, chapters DESC LIMIT 1`,
			a.ID, kind, n, studyChapters, storage).Scan(&study)
		if errors.Is(err, sql.ErrNoRows) {
			u, err := s.usage(ctx, a.ID)
			if err != nil {
				return "", err
			}
			if u.Studies >= maxNewStudies {
				at, err := s.freeAt(ctx, 1, `account = $2 AND studies > 0`, a.ID)
				return "", errors.Join(err, &Error{Status: http.StatusTooManyRequests, Code: "daily_limit", RetryAt: at, Message: "Lichess allows no more new studies for this account today. Try again tomorrow"})
			}
			name := logStudies
			if kind == "file" {
				name = fileStudies
			}
			if study, err = s.lichess.createStudy(ctx, a.Token, name); err != nil {
				return "", err
			}
			created = 1
			if _, err := s.db.ExecContext(ctx, `INSERT INTO studies VALUES ($1, $2, $3, $4, 1)`, study, a.ID, storage, kind); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
		if err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`INSERT INTO usage VALUES ($1, $2, $3, $4, $5)`, a.ID, s.now().Unix(), n, created, flagInt(big)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE studies SET storage = $1, chapters = chapters + $2 WHERE id = $3`, storage, n, study); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO blocks (id, account, storage, study, kind, games, seq, state)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (id) DO UPDATE SET account = excluded.account, storage = excluded.storage,
				study = excluded.study, kind = excluded.kind, games = excluded.games, seq = excluded.seq, state = excluded.state`, b.id, a.ID, storage, study, kind, n, seq, statePending)
			return err
		}); err != nil {
			return "", err
		}
		err = s.lichess.importGames(ctx, a.Token, study, b.games)
		if errors.Is(err, errGone) {
			// The user deleted this study.
			if _, err := s.db.ExecContext(ctx, `DELETE FROM studies WHERE id = $1`, study); err != nil {
				return "", err
			}
			continue
		}
		if err != nil {
			return "", err
		}
		back, err := s.fetch(ctx, a, study, b.id)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(back.Bytes(), b.packed.Bytes()) {
			return "", errChanged
		}
		return study, nil
	}
}

var (
	errMissing = &Error{Status: http.StatusBadGateway, Message: "games are missing on Lichess"}
	errChanged = &Error{Status: http.StatusBadGateway, Message: "the games on Lichess were changed"}
)

// fetch reads one block from Lichess. It needs no key and checks no secret.
func (s *Store) fetch(ctx context.Context, a account, study, id string) (codec.Packed, error) {
	chapters, err := s.lichess.export(ctx, a.Token, study)
	if errors.Is(err, errGone) {
		return codec.Packed{}, errMissing
	}
	if err != nil {
		return codec.Packed{}, err
	}
	_, games := byBlock(chapters)
	if games[id] == nil {
		return codec.Packed{}, errMissing
	}
	p, err := codec.Read(joinPGN(games[id]))
	if err != nil {
		return p, fmt.Errorf("%w: %w", errChanged, err)
	}
	return p, nil
}

// clean deletes games of blocks that are marked as garbage, at most limit
// requests of them, or all if limit is 0. The caller holds the account.
func (s *Store) clean(ctx context.Context, a account, where string, limit int, args ...any) error {
	for {
		var study string
		err := s.db.QueryRowContext(ctx, `SELECT study FROM blocks WHERE account = $1 AND state = $2 AND `+where+` LIMIT 1`,
			append([]any{a.ID, stateGarbage}, args...)...).Scan(&study)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		garbage := map[string]bool{}
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM blocks WHERE study = $1 AND state = $2`, study, stateGarbage)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			garbage[id] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		chapters, err := s.lichess.export(ctx, a.Token, study)
		gone := errors.Is(err, errGone)
		if err != nil && !gone {
			return err
		}
		left := len(chapters)
		for _, c := range chapters {
			if !garbage[c.block] {
				continue
			}
			if err := s.lichess.deleteChapter(ctx, a.Token, study, c.id); err != nil {
				return err
			}
			left--
			if limit--; limit == 0 {
				return nil
			}
		}
		if err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`DELETE FROM blocks WHERE study = $1 AND state = $2`, study, stateGarbage); err != nil {
				return err
			}
			if gone {
				_, err := tx.Exec(`DELETE FROM studies WHERE id = $1`, study)
				return err
			}
			// A study without our games is free for any storage. Lichess keeps one empty chapter.
			_, err := tx.Exec(`UPDATE studies SET chapters = $1, storage = CASE WHEN EXISTS (SELECT 1 FROM blocks WHERE study = studies.id) THEN storage ELSE NULL END WHERE id = $2`,
				max(1, left), study)
			return err
		}); err != nil {
			return err
		}
		if limit > 0 {
			return nil
		}
	}
}

// ---- Writing a commit ----

// extra is what a commit changes in the index besides its own blocks.
type extra func(tx *sql.Tx, seq uint32) error

// commit adds one commit to an open storage and makes it visible once it is
// on Lichess and read back. The caller holds the storage.
func (s *Store) commit(ctx context.Context, a account, st *storage, kind byte, body []byte, more extra) (c commit, err error) {
	current := st.state.Load()
	seq, previous := current.head()
	raw := newCommit(kind, seq+1, s.now(), previous, body)
	packed := pack(raw)
	if kind == kindSQL && len(packed) > maxCommitBytes {
		return c, &Error{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("this change takes %d bytes after compression, and one request may take %d. Split it into smaller ones", len(packed), maxCommitBytes)}
	}
	blocks, err := logBlocks(st, seq+1, packed)
	if err != nil {
		return c, err
	}
	next := current.clone()
	if _, _, err := next.apply(packed, true); err != nil {
		return c, fmt.Errorf("check the commit: %w", err)
	}
	last := &next.history[len(next.history)-1]
	last.Games, last.Bytes = countGames(blocks), countBytes(blocks)

	release, err := s.hold(ctx, a.ID)
	if err != nil {
		return c, err
	}
	defer release()
	// From here on a client that hangs up does not stop the write halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	db0, log0, _ := current.sizes()
	db1, log1, _ := next.sizes()
	grow := db1 + log1 - db0 - log0
	if kind == kindDelete || kind == kindFile { // a delete makes room, and a file was counted before
		grow = 0
	}
	if err := s.fits(ctx, a.ID, grow); err != nil {
		return c, err
	}
	if err := s.room(ctx, a, last.Games, false); err != nil {
		return c, err
	}
	// Leftovers of a failed write would look like a second commit with this number.
	if err := s.clean(ctx, a, `storage = $3 AND kind = 'log'`, 0, st.id); err != nil {
		return c, err
	}
	defer func() {
		if err != nil {
			s.discard(ctx, a, blocks)
		}
	}()
	for _, b := range blocks {
		if _, err := s.place(ctx, a, st.id, "log", b, seq+1, false); err != nil {
			return c, err
		}
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		for _, b := range blocks {
			if _, err := tx.Exec(`UPDATE blocks SET state = $1 WHERE id = $2`, stateLive, b.id); err != nil {
				return err
			}
		}
		if more != nil {
			if err := more(tx, seq+1); err != nil {
				return err
			}
		}
		return saveStorage(tx, a.ID, st.id, next)
	})
	if err != nil {
		return c, err
	}
	st.state.Store(next)
	return *last, nil
}

// discard removes blocks that a failed write left behind. What does not work
// now is done before the next write.
func (s *Store) discard(ctx context.Context, a account, blocks []block) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute) // also when the write ran out of time
	defer cancel()
	for _, b := range blocks {
		if _, err := s.db.ExecContext(ctx, `UPDATE blocks SET state = $1 WHERE id = $2`, stateGarbage, b.id); err != nil {
			log.Printf("discard a failed write: %v", err)
			return
		}
	}
	for _, b := range blocks {
		if err := s.clean(ctx, a, `id = $3`, 0, b.id); err != nil {
			log.Printf("clean up a failed write: %v", err)
			s.wake()
			return
		}
	}
}

func saveStorage(tx *sql.Tx, account, id string, st *state) error {
	seq, head := st.head()
	db, logged, files := st.sizes()
	_, err := tx.Exec(`INSERT INTO storages (account, id, name, created, seq, head, db_bytes, log_bytes, file_bytes, files)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (account, id) DO UPDATE SET name = excluded.name, seq = excluded.seq, head = excluded.head,
		db_bytes = excluded.db_bytes, log_bytes = excluded.log_bytes, file_bytes = excluded.file_bytes, files = excluded.files`,
		account, id, st.name, st.created.Unix(), seq, head[:], db, logged, files, len(st.files))
	return err
}

// ---- Reading the log ----

type found struct {
	seq      uint32
	hash     digest
	previous []byte
	packed   []byte
	blocks   []foundBlock
}

type foundBlock struct {
	id, study string
	games     int
	bytes     int
}

type partial struct {
	seq   uint32
	parts [][]byte
	left  int
	from  []foundBlock
}

// load reads the log of a storage from Lichess and replays it. That is also
// recovery: the index only adds checks. The caller holds the storage.
func (s *Store) load(ctx context.Context, a account, id string, key []byte) (st *state, warning string, err error) {
	var seq uint32
	var head []byte
	err = s.db.QueryRowContext(ctx, `SELECT seq, head FROM storages WHERE account = $1 AND id = $2`, a.ID, id).Scan(&seq, &head)
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	// Also reads studies the index does not know, such as on a new server.
	studies, err := s.lichess.findStudies(ctx, a, logStudies)
	if err != nil {
		return nil, "", err
	}
	owner := map[string]string{} // of the studies in the index
	rows, err := s.db.QueryContext(ctx, `SELECT id, coalesce(storage, '-') FROM studies WHERE account = $1 AND kind = 'log'`, a.ID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var study, storage string
		if err := rows.Scan(&study, &storage); err != nil {
			return nil, "", err
		}
		owner[study] = storage
		if storage == id && !slices.Contains(studies, study) {
			studies = append(studies, study)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	garbage := map[string]bool{}
	marked, err := s.db.QueryContext(ctx, `SELECT id FROM blocks WHERE account = $1 AND storage = $2 AND state <> $3`, a.ID, id, stateLive)
	if err != nil {
		return nil, "", err
	}
	defer marked.Close()
	for marked.Next() {
		var block string
		if err := marked.Scan(&block); err != nil {
			return nil, "", err
		}
		garbage[block] = true
	}
	if err := marked.Err(); err != nil {
		return nil, "", err
	}

	type sealed struct {
		foundBlock
		pgn     string
		content []byte
		err     error
	}
	var read []sealed
	pending, damaged, wrong := map[string]*partial{}, 0, 0
	newStudies := map[string]chapterCount{}
	for _, study := range studies {
		if o, ok := owner[study]; ok && o != id {
			continue
		}
		chapters, err := s.lichess.export(ctx, a.Token, study)
		if errors.Is(err, errGone) {
			continue // the chain below shows whether it mattered
		}
		if err != nil {
			return nil, "", err
		}
		order, games := byBlock(chapters)
		if _, ok := owner[study]; !ok {
			n := chapterCount{chapters: len(chapters)}
			if len(order) > 0 {
				n.storage = order[0][:len(id)]
			}
			newStudies[study] = n
		}
		for _, block := range order {
			if strings.HasPrefix(block, id) && !garbage[block] {
				read = append(read, sealed{foundBlock: foundBlock{id: block, study: study, games: len(games[block])}, pgn: joinPGN(games[block])})
			}
		}
	}
	parallel(len(read), func(i int) {
		b := &read[i]
		var p codec.Packed
		if p, b.err = codec.Read(b.pgn); b.err == nil {
			b.bytes = p.Size()
			b.content, b.err = p.Value(key)
		}
	})
	for _, b := range read {
		if errors.Is(b.err, codec.ErrWrongKey) {
			wrong++
			continue
		}
		r := &reader{b: b.content}
		kind, name, n := r.number(1), string(r.take(4)), uint32(r.number(4))
		part, parts := int(r.number(2)), int(r.number(2))
		if b.err != nil || r.bad || kind != 1 || part >= parts {
			damaged++
			continue
		}
		c := pending[name]
		if c == nil {
			c = &partial{n, make([][]byte, parts), parts, nil}
			pending[name] = c
		}
		if part >= len(c.parts) || c.parts[part] != nil {
			damaged++
			continue
		}
		c.parts[part] = r.b
		c.left--
		c.from = append(c.from, b.foundBlock)
	}
	commits := map[string][]*found{} // by the hash they follow
	unfinished, complete := 0, 0
	for _, p := range pending {
		if p.left > 0 {
			unfinished++
			continue
		}
		packed := bytes.Join(p.parts, nil)
		raw, err := expand(packed)
		if err != nil || len(raw) < 21 {
			damaged++
			continue
		}
		complete++
		c := &found{seq: p.seq, hash: sha256.Sum256(raw), previous: raw[13:21], packed: packed, blocks: p.from}
		commits[string(c.previous)] = append(commits[string(c.previous)], c)
	}
	if complete == 0 {
		switch {
		case wrong > 0:
			return nil, "", errWrongKey
		case known || damaged > 0 || unfinished > 0:
			return nil, "", &Error{Status: http.StatusBadGateway, Message: "the games of this storage are missing or damaged on Lichess"}
		}
		return nil, "", errNoStorage
	}
	chain := longest(commits, head)
	if known {
		if int(seq) > len(chain) || !bytes.Equal(chain[seq-1].hash[:], head) {
			return nil, "", &Error{Status: http.StatusBadGateway, Message: fmt.Sprintf("commit %d or one before it is missing or damaged on Lichess, so this storage is not opened with only part of its data", seq)}
		}
	} else if last := newest(commits); last > uint32(len(chain)) {
		return nil, "", &Error{Status: http.StatusBadGateway, Message: fmt.Sprintf("commit %d is missing or damaged on Lichess, so this storage is not opened with only part of its data", len(chain)+1)}
	}
	if damaged+unfinished+wrong > 0 {
		warning = "Some games in this storage's studies belong to no complete write, and were ignored. That is normal after a write that failed. If you deleted or changed games on Lichess, the newest change may be missing."
	}

	st = &state{files: map[string]file{}}
	var live []foundBlock
	type fileBlock struct {
		foundBlock
		seq uint32
	}
	var fileBlocks []fileBlock
	dead := map[string]bool{}
	seqs := []uint32{}
	for i, c := range chain {
		added, replaced, err := st.apply(c.packed, i == len(chain)-1)
		if err != nil {
			return nil, "", fmt.Errorf("replay commit %d: %w", c.seq, err)
		}
		last := &st.history[len(st.history)-1]
		for _, b := range c.blocks {
			last.Games += b.games
			last.Bytes += b.bytes
			live, seqs = append(live, b), append(seqs, c.seq)
		}
		if replaced != nil {
			for part := range replaced.studies {
				dead[blockID(id, replaced.id, part)] = true
			}
		}
		if added != nil {
			for part, study := range added.studies {
				fileBlocks = append(fileBlocks, fileBlock{foundBlock{blockID(id, added.id, part), study, 0, 0}, c.seq})
			}
		}
	}
	return st, warning, s.tx(ctx, func(tx *sql.Tx) error {
		for study, n := range newStudies {
			if _, err := tx.Exec(`INSERT INTO studies VALUES ($1, $2, nullif($3, ''), 'log', $4) ON CONFLICT DO NOTHING`, study, a.ID, n.storage, n.chapters); err != nil {
				return err
			}
		}
		for i, b := range live {
			if _, err := tx.Exec(`INSERT INTO blocks (id, account, storage, study, kind, games, seq, state) VALUES ($1, $2, $3, $4, 'log', $5, $6, $7) ON CONFLICT DO NOTHING`, b.id, a.ID, id, b.study, b.games, seqs[i], stateLive); err != nil {
				return err
			}
		}
		for _, b := range fileBlocks {
			state := stateLive
			if dead[b.id] {
				if known {
					continue // the index has already dealt with it
				}
				state = stateGarbage
			}
			// How full these studies are is not known, so they take nothing new
			// until something in them is deleted.
			if _, err := tx.Exec(`INSERT INTO studies VALUES ($1, $2, $3, 'file', $4) ON CONFLICT DO NOTHING`, b.study, a.ID, id, studyChapters); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO blocks (id, account, storage, study, kind, games, seq, state) VALUES ($1, $2, $3, $4, 'file', $5, $6, $7) ON CONFLICT DO NOTHING`, b.id, a.ID, id, b.study, b.games, b.seq, state); err != nil {
				return err
			}
		}
		return saveStorage(tx, a.ID, id, st)
	})
}

type chapterCount struct {
	storage  string
	chapters int
}

// longest follows the chain from its start. Where two commits follow the same
// one, a write failed and could not be cleaned up. The one that the index knows or
// that others follow counts.
func longest(commits map[string][]*found, head []byte) []*found {
	at := []*found{}
	link := string(make([]byte, 8))
	for {
		var next *found
		for _, c := range commits[link] {
			if c.seq != uint32(len(at)+1) {
				continue
			}
			if bytes.Equal(c.hash[:], head) {
				next = c
				break
			}
			if next == nil || len(commits[string(c.hash[:8])]) > len(commits[string(next.hash[:8])]) {
				next = c
			}
		}
		if next == nil {
			return at
		}
		at = append(at, next)
		link = string(next.hash[:8])
	}
}

func newest(commits map[string][]*found) (seq uint32) {
	for _, list := range commits {
		for _, c := range list {
			seq = max(seq, c.seq)
		}
	}
	return seq
}

func validText(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}
