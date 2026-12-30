package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

const maxFileName = 512

// blockID names a block of a file. Only the storage key's holder can tell which file.
func blockID(storage, file string, part int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%d", file, part))
	return storage + hex.EncodeToString(sum[:8])
}

func validName(name string) bool {
	if name == "" || !validText(name, maxFileName) || strings.Contains(name, `\`) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

type fileInfo struct {
	file
	Games     int      `json:"games"`
	Uploading *jobInfo `json:"uploading,omitempty"`
}

// listFiles returns the files whose names start with a prefix, by name. Files
// still on their way to Lichess are listed too, and say so.
func (s *Store) listFiles(ctx context.Context, a account, id, prefix string) ([]fileInfo, error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return nil, err
	}
	games, err := s.gamesByBlock(ctx, a, id)
	if err != nil {
		return nil, err
	}
	list := []fileInfo{}
	at := map[string]int{}
	for name, f := range st.state.Load().files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		n := 0
		for part := range f.studies {
			n += games[blockID(id, f.id, part)]
		}
		list = append(list, fileInfo{file: f, Games: n})
	}
	slices.SortFunc(list, func(a, b fileInfo) int { return strings.Compare(a.Name, b.Name) })
	for i, f := range list {
		at[f.Name] = i
	}
	jobs, err := s.jobs(ctx, `account = ? AND storage = ?`, a.ID, id)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		f, err := j.file(st.key)
		if err != nil {
			return nil, err
		}
		info, err := s.jobInfo(ctx, a, j)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		if i, ok := at[f.Name]; ok {
			list[i].Uploading = &info
		} else {
			list = append(list, fileInfo{file: f, Games: j.games, Uploading: &info})
		}
	}
	return list, nil
}

func (s *Store) gamesByBlock(ctx context.Context, a account, id string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, games FROM blocks WHERE account = ? AND storage = ? AND kind = 'file'`, a.ID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	games := map[string]int{}
	for rows.Next() {
		var block string
		var n int
		if err := rows.Scan(&block, &n); err != nil {
			return nil, err
		}
		games[block] = n
	}
	return games, rows.Err()
}

// readFile returns a file from Lichess, or from memory if it was read before.
// A file still on its way comes from staging, unless an older one is there.
func (s *Store) readFile(ctx context.Context, a account, id, name string) (f file, data []byte, uploading bool, err error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return f, nil, false, err
	}
	if f := st.state.Load().file(name); f != nil {
		data, err := s.fileData(ctx, a, st, *f)
		return *f, data, false, err
	}
	jobs, err := s.jobs(ctx, `account = ? AND storage = ?`, a.ID, id)
	if err != nil {
		return f, nil, false, err
	}
	for _, j := range jobs {
		if f, err = j.file(st.key); err == nil && f.Name == name {
			data, err = s.staged(ctx, j, st.key)
			return f, data, true, err
		}
	}
	return file{}, nil, false, errNotFound
}

func (s *Store) fileData(ctx context.Context, a account, st *storage, f file) ([]byte, error) {
	st.mu.Lock()
	data, ok := st.cache[f.id]
	st.mu.Unlock()
	if ok {
		return data, nil
	}
	if err := s.mayRead(a); err != nil {
		return nil, err
	}
	pgns := make([]string, len(f.studies))
	studies := map[string]map[string][]chapter{} // several blocks can share a study
	for part, study := range f.studies {
		if studies[study] == nil {
			chapters, err := s.lichess.export(ctx, a.Token, study)
			if errors.Is(err, errGone) {
				return nil, errMissing
			}
			if err != nil {
				return nil, err
			}
			_, studies[study] = byBlock(chapters)
		}
		games := studies[study][blockID(st.id, f.id, part)]
		if games == nil {
			return nil, errMissing
		}
		pgns[part] = joinPGN(games)
	}
	contents, errs := make([][]byte, len(pgns)), make([]error, len(pgns))
	parallel(len(pgns), func(part int) {
		p, err := codec.Read(pgns[part])
		if err != nil {
			errs[part] = fmt.Errorf("%w: %w", errChanged, err)
			return
		}
		content, err := p.Value(st.key)
		if err != nil || len(content) == 0 || content[0] != 2 {
			errs[part] = errChanged
			return
		}
		contents[part] = content[1:]
	})
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	data, err := unpackFile(bytes.Join(contents, nil), f)
	if err != nil {
		return nil, err
	}
	st.remember(f.id, data)
	return data, nil
}

func unpackFile(packed []byte, f file) ([]byte, error) {
	data, err := expand(packed)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); len(data) != f.Size || hex.EncodeToString(sum[:]) != f.Hash {
		return nil, errChanged
	}
	return data, nil
}

func (st *storage) remember(id string, data []byte) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.cache[id] = data
}

func (st *storage) forget(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.cache, id)
}

// fileBlocks compresses, cuts and encrypts a file.
func fileBlocks(st *storage, f file, packed []byte) ([]block, error) {
	const room = blockBytes - 1
	parts := (len(packed) + room - 1) / room
	blocks, errs := make([]block, parts), make([]error, parts)
	parallel(parts, func(part int) {
		content := append([]byte{2}, packed[part*room:min(len(packed), (part+1)*room)]...)
		blocks[part], errs[part] = sealBlock(st.key, content, blockID(st.id, f.id, part))
	})
	return blocks, errors.Join(errs...)
}

type upload struct {
	Size       int    `json:"size"`
	Compressed int    `json:"compressed"`
	Games      int    `json:"games"`
	Direct     bool   `json:"direct"`           // stored at once, not over days
	Days       int    `json:"days"`             // about, for a big file
	Left       int    `json:"left"`             // games left today
	Replaces   bool   `json:"replaces"`         // a file with this name exists
	Free       int64  `json:"free"`             // bytes left in the account
	Queued     string `json:"queued,omitempty"` // the ID of the big file's job
}

// putFile stores a file at once if it is small, or queues it if the caller
// agreed to that. With dry, it only says what would happen.
func (s *Store) putFile(ctx context.Context, a account, id, name, contentType string, data []byte, dry, queue bool) (u upload, err error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return u, err
	}
	if !dry {
		if err := a.mayWrite(); err != nil {
			return u, err
		}
	}
	if !validName(name) {
		return u, &Error{Status: http.StatusBadRequest, Message: "a file name has 1 to 512 bytes, / for folders, and no empty, . or .. parts, backslashes or control characters"}
	}
	if !validText(contentType, 200) {
		return u, &Error{Status: http.StatusBadRequest, Message: "the Content-Type is too long or not plain text"}
	}
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return u, err
	}
	defer release()
	if _, err := s.opened(a.ID, id); err != nil {
		return u, err
	}
	sum := sha256.Sum256(data)
	raw := make([]byte, 8)
	rand.Read(raw)
	f := file{Name: name, Type: contentType, Size: len(data), Hash: hex.EncodeToString(sum[:]), id: hex.EncodeToString(raw)}
	packed := pack(data)
	blocks, err := fileBlocks(st, f, packed)
	if err != nil {
		return u, err
	}
	u = upload{Size: f.Size, Compressed: len(packed), Games: countGames(blocks), Direct: len(packed) <= directBytes}
	old := st.state.Load().file(name)
	u.Replaces = old != nil
	used, err := s.space(ctx, a.ID)
	if err != nil {
		return u, err
	}
	u.Free = max(0, s.limits.AccountBytes-used)
	today, err := s.usage(ctx, a.ID)
	if err != nil {
		return u, err
	}
	left := min(s.limits.UserGames-today.Games, s.limits.ServerGames-today.Server)
	u.Left = max(0, left)
	if !u.Direct {
		first := min(max(0, min(a.Budget-today.Big, left)), u.Games)
		u.Days = (u.Games - first + a.Budget - 1) / max(1, a.Budget)
		if first > 0 {
			u.Days++
		}
	}
	grow := int64(f.Size)
	if old != nil {
		grow -= int64(old.Size)
	}
	jobs, err := s.jobs(ctx, `account = ?`, a.ID)
	if err != nil {
		return u, err
	}
	for _, j := range jobs {
		if j.storage == id {
			if waiting, err := j.file(st.key); err != nil {
				return u, err
			} else if waiting.Name == name {
				return u, &Error{Status: http.StatusConflict, Message: "a file with this name is still being sent. Cancel it first"}
			}
		}
	}
	if dry {
		return u, s.fits(ctx, a.ID, grow)
	}
	if u.Direct {
		return u, s.putDirect(ctx, a, st, f, old, blocks, data, grow)
	}
	if !queue {
		return u, &Error{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf(
			"this file takes %d games and about %d days to send. Repeat the request with ?queue=1 to agree to that", u.Games, u.Days)}
	}
	u.Queued = f.id
	return u, s.enqueue(ctx, a, st, f, blocks, grow)
}

func (s *Store) putDirect(ctx context.Context, a account, st *storage, f file, old *file, blocks []block, data []byte, grow int64) (err error) {
	seq, _ := st.state.Load().head()
	release, err := s.hold(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	defer func() {
		if err != nil {
			release, holdErr := s.hold(ctx, a.ID)
			if holdErr == nil {
				defer release()
				s.discard(ctx, a, blocks)
			}
		}
	}()
	err = func() error {
		defer release()
		if err := s.fits(ctx, a.ID, grow); err != nil {
			return err
		}
		// The commit that lists the file takes a few games too.
		if err := s.room(ctx, a, countGames(blocks)+5, false); err != nil {
			return err
		}
		for _, b := range blocks {
			study, err := s.place(ctx, a, st.id, "file", b, seq+1, false)
			if err != nil {
				return err
			}
			f.studies = append(f.studies, study)
		}
		return nil
	}()
	if err != nil {
		return err
	}
	if err := s.commitFile(ctx, a, st, f, old, nil); err != nil {
		return err
	}
	st.remember(f.id, data)
	s.note(ctx, a.ID, st.id, "File stored, %d bytes in %d games", f.Size, countGames(blocks))
	return nil
}

// commitFile adds a file to the log, and marks the games of the one it replaces for deletion.
func (s *Store) commitFile(ctx context.Context, a account, st *storage, f file, old *file, more extra) error {
	_, err := s.commit(ctx, a, st, kindFile, fileBody(f), func(tx *sql.Tx, seq uint32) error {
		for part := range f.studies {
			if _, err := tx.Exec(`UPDATE blocks SET state = ?, seq = ? WHERE id = ?`, stateLive, seq, blockID(st.id, f.id, part)); err != nil {
				return err
			}
		}
		if err := discardFile(tx, st.id, old); err != nil || more == nil {
			return err
		}
		return more(tx, seq)
	})
	if err == nil && old != nil {
		st.forget(old.id)
		s.wake()
	}
	return err
}

func discardFile(tx *sql.Tx, storage string, f *file) error {
	if f == nil {
		return nil
	}
	for part := range f.studies {
		if _, err := tx.Exec(`UPDATE blocks SET state = ? WHERE id = ?`, stateGarbage, blockID(storage, f.id, part)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) deleteFile(ctx context.Context, a account, id, name string) error {
	if a.Suspended {
		return errBanned
	}
	if a.Token == "" {
		return errNotConnected
	}
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return err
	}
	defer release()
	st, err := s.opened(a.ID, id)
	if err != nil {
		return err
	}
	old := st.state.Load().file(name)
	if old == nil {
		jobs, err := s.jobs(ctx, `account = ? AND storage = ?`, a.ID, id)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if f, err := j.file(st.key); err == nil && f.Name == name {
				return s.cancelJob(ctx, a, j.id)
			}
		}
		return errNotFound
	}
	if _, err := s.commit(ctx, a, st, kindDelete, putString(nil, name), func(tx *sql.Tx, _ uint32) error {
		return discardFile(tx, id, old)
	}); err != nil {
		return err
	}
	st.forget(old.id)
	s.note(ctx, a.ID, id, "File deleted, %d bytes", old.Size)
	s.wake()
	return nil
}

// ---- The games themselves ----

type blockInfo struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Games int    `json:"games"`
	Seq   uint32 `json:"commit"`
	About string `json:"about"` // the commit's note
	What  string `json:"what"`  // the commit's kind
	Study string `json:"study"`
}

// blocks lists the groups of games of a storage, the newest first.
func (s *Store) blocks(ctx context.Context, a account, id string) ([]blockInfo, error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return nil, err
	}
	history := st.state.Load().history
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, games, seq, study FROM blocks
		WHERE account = ? AND storage = ? AND state = ? ORDER BY seq = 0 DESC, seq DESC, rowid`, a.ID, id, stateLive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []blockInfo{}
	for rows.Next() {
		var b blockInfo
		if err := rows.Scan(&b.ID, &b.Kind, &b.Games, &b.Seq, &b.Study); err != nil {
			return nil, err
		}
		if b.Seq == 0 {
			b.About, b.What = "big file on its way", string(rune(kindFile))
		} else if int(b.Seq) <= len(history) {
			b.About, b.What = history[b.Seq-1].Note, history[b.Seq-1].Kind
		}
		b.Study = s.lichess.base + "/study/" + b.Study
		list = append(list, b)
	}
	return list, rows.Err()
}

// games reads one block from Lichess and shows what every move carries.
func (s *Store) games(ctx context.Context, a account, id, block string) ([]codec.GameTrace, error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return nil, err
	}
	var study string
	err = s.db.QueryRowContext(ctx, `SELECT study FROM blocks WHERE account = ? AND storage = ? AND id = ? AND state = ?`, a.ID, id, block, stateLive).Scan(&study)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.mayRead(a); err != nil {
		return nil, err
	}
	chapters, err := s.lichess.export(ctx, a.Token, study)
	if err != nil {
		return nil, err
	}
	_, games := byBlock(chapters)
	if games[block] == nil {
		return nil, errMissing
	}
	traces, err := codec.Trace(joinPGN(games[block]), st.key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errChanged, err)
	}
	return traces, nil
}

// ---- Values from before storages ----

type oldValue struct {
	ID    int64  `json:"id"`
	Key   string `json:"key"`
	Type  string `json:"type"`
	Size  int    `json:"size"`
	Games int    `json:"games"`
	Study string `json:"study"`
}

func (s *Store) oldValues(ctx context.Context, a account) ([]oldValue, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, key, content_type, size, json_array_length(games), study FROM old_values WHERE account = ? ORDER BY key`, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []oldValue{}
	for rows.Next() {
		var v oldValue
		if err := rows.Scan(&v.ID, &v.Key, &v.Type, &v.Size, &v.Games, &v.Study); err != nil {
			return nil, err
		}
		v.Study = s.lichess.base + "/study/" + v.Study
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) oldValue(ctx context.Context, a account, id string) (v oldValue, data []byte, traces []codec.GameTrace, err error) {
	var sum []byte
	var games, study string
	err = s.db.QueryRowContext(ctx, `SELECT key, content_type, digest, games, study FROM old_values WHERE account = ? AND id = ?`, a.ID, id).
		Scan(&v.Key, &v.Type, &sum, &games, &study)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil, nil, errNotFound
	}
	if err != nil {
		return v, nil, nil, err
	}
	if err := s.mayRead(a); err != nil {
		return v, nil, nil, err
	}
	chapters, err := s.lichess.export(ctx, a.Token, study)
	if err != nil {
		return v, nil, nil, err
	}
	var wanted []chapter
	for id := range strings.SplitSeq(strings.Trim(games, `[]"`), `","`) {
		i := slices.IndexFunc(chapters, func(c chapter) bool { return c.id == id })
		if i < 0 {
			return v, nil, nil, errMissing
		}
		wanted = append(wanted, chapters[i])
	}
	pgn := joinPGN(wanted)
	if data, err = codec.Decode(pgn); err != nil {
		return v, nil, nil, fmt.Errorf("%w: %w", errChanged, err)
	}
	if now := sha256.Sum256(data); !bytes.Equal(now[:], sum) {
		return v, nil, nil, errChanged
	}
	traces, err = codec.Trace(pgn, nil)
	return v, data, traces, err
}
