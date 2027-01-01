package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
)

// Big files wait in staging, already compressed, encrypted and cut. The worker
// sends some blocks every day. It needs neither the key nor the user until the
// last step, which adds the file to the log.

const (
	partIndex   = 4 + sha256.Size // length and hash of a staged block
	maxFailures = 5               // in a row, before a job pauses
	garbageStep = 10              // chapters to delete in one turn
)

type job struct {
	id, account, storage string
	meta                 []byte
	size                 int
	index                []byte
	games                int
	sent, checked        int
	paused               bool
	problem              string
	created              int64
}

type jobInfo struct {
	ID      string    `json:"id"`
	Storage string    `json:"storage"`
	Size    int       `json:"size"`
	Games   int       `json:"games"`
	Sent    int       `json:"sentGames"`
	Percent int       `json:"percent"`
	State   string    `json:"state"` // sending, checking, finishing or paused
	Problem string    `json:"problem,omitempty"`
	Started time.Time `json:"started"`
	Done    time.Time `json:"estimatedDone"`
}

type jobMeta struct {
	Name, Type, Hash string
}

func (j job) parts() int { return len(j.index) / partIndex }

// part returns where a block is in the staged object, and its hash.
func (j job) part(n int) (offset, length int64, sum []byte) {
	for i := range n + 1 {
		offset += length
		entry := j.index[i*partIndex:]
		length, sum = int64(binary.BigEndian.Uint32(entry)), entry[4:partIndex]
	}
	return offset, length, sum
}

func (j job) file(key []byte) (f file, err error) {
	p, err := codec.Unpack(j.meta)
	if err != nil {
		return f, err
	}
	data, err := p.Value(key)
	if err != nil {
		return f, err
	}
	var m jobMeta
	err = json.Unmarshal(data, &m)
	return file{Name: m.Name, Type: m.Type, Hash: m.Hash, Size: j.size, Time: time.Unix(j.created, 0).UTC(), id: j.id}, err
}

func (s *Store) jobs(ctx context.Context, where string, args ...any) ([]job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account, storage, meta, size, parts, games, sent, checked, paused, problem, created
		FROM jobs WHERE `+where+` ORDER BY created`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.account, &j.storage, &j.meta, &j.size, &j.index, &j.games, &j.sent, &j.checked, &j.paused, &j.problem, &j.created); err != nil {
			return nil, err
		}
		list = append(list, j)
	}
	return list, rows.Err()
}

// enqueue stages a big file. The caller holds the storage.
func (s *Store) enqueue(ctx context.Context, a account, st *storage, f file, blocks []block, grow int64) error {
	release, err := s.hold(ctx, a.ID)
	if err != nil {
		return err
	}
	defer release()
	if waiting, err := s.jobs(ctx, `account = $1`, a.ID); err != nil {
		return err
	} else if len(waiting) > 0 {
		return &Error{Status: http.StatusConflict, Message: "another big file is still being sent. One at a time"}
	}
	if err := s.fits(ctx, a.ID, grow); err != nil {
		return err
	}
	meta, err := json.Marshal(jobMeta{f.Name, f.Type, f.Hash})
	if err != nil {
		return err
	}
	sealed, err := codec.Seal(meta, st.key)
	if err != nil {
		return err
	}
	var index, staged []byte
	for _, b := range blocks {
		data := b.packed.Bytes()
		sum := sha256.Sum256(data)
		index = append(binary.BigEndian.AppendUint32(index, uint32(len(data))), sum[:]...)
		staged = append(staged, data...)
	}
	// The row comes first, so that a crash never leaves a staged file nobody knows.
	if _, err = s.db.ExecContext(ctx, `INSERT INTO jobs (id, account, storage, meta, size, parts, games, paused, problem, created) VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, $9)`,
		f.id, a.ID, st.id, sealed.Bytes(), f.Size, index, countGames(blocks), "the upload was interrupted. Cancel it and send the file again", s.now().Unix()); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	if err = s.staging.put(ctx, f.id, staged); err != nil {
		// Whether anything was stored is not known, so try to remove it.
		if removed := s.staging.remove(ctx, f.id); removed == nil {
			_, removed = s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id = $1`, f.id)
			err = errors.Join(err, removed)
		}
		log.Printf("stage a file: %v", err)
		return &Error{Status: http.StatusBadGateway, Message: "the server could not keep this file for sending. Nothing was stored, try again later"}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET paused = 0, problem = '' WHERE id = $1`, f.id); err != nil {
		return err
	}
	s.note(ctx, a.ID, st.id, "Big file queued, %d bytes in %d games", f.Size, countGames(blocks))
	s.wake()
	return nil
}

// staged puts a waiting file back together from its staged copy.
func (s *Store) staged(ctx context.Context, j job, key []byte) ([]byte, error) {
	last, length, _ := j.part(j.parts() - 1)
	all, err := s.staging.get(ctx, j.id, 0, last+length)
	if err != nil {
		return nil, fmt.Errorf("read staged file: %w", err)
	}
	var packed []byte
	for n := range j.parts() {
		offset, length, sum := j.part(n)
		data := all[offset : offset+length]
		if now := sha256.Sum256(data); string(now[:]) != string(sum) {
			return nil, errStaged
		}
		p, err := codec.Unpack(data)
		if err != nil {
			return nil, errStaged
		}
		content, err := p.Value(key)
		if err != nil || len(content) == 0 {
			return nil, errStaged
		}
		packed = append(packed, content[1:]...)
	}
	f, err := j.file(key)
	if err != nil {
		return nil, err
	}
	return unpackFile(packed, f)
}

var errStaged = &Error{Status: http.StatusInternalServerError, Message: "the waiting copy of this file is damaged. Cancel it and upload the file again"}

func (s *Store) findJob(ctx context.Context, a account, id string) (job, error) {
	list, err := s.jobs(ctx, `account = $1 AND id = $2`, a.ID, id)
	if err != nil {
		return job{}, err
	}
	if len(list) == 0 {
		return job{}, errNotFound
	}
	return list[0], nil
}

func (s *Store) pauseJob(ctx context.Context, a account, id string, on bool) error {
	if !on {
		if err := a.mayWrite(); err != nil {
			return err
		}
	}
	r, err := s.db.ExecContext(ctx, `UPDATE jobs SET paused = $1, problem = '' WHERE account = $2 AND id = $3`, flagInt(on), a.ID, id)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, errNotFound)
	}
	s.mu.Lock()
	delete(s.retry, a.ID)
	s.mu.Unlock()
	s.wake()
	return nil
}

// cancelJob drops a waiting file. The worker deletes the games already sent.
func (s *Store) cancelJob(ctx context.Context, a account, id string) error {
	release, err := s.hold(ctx, a.ID)
	if err != nil {
		return err
	}
	defer release()
	j, err := s.findJob(ctx, a, id)
	if err != nil {
		return err
	}
	if err := s.staging.remove(ctx, j.id); err != nil {
		return err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		for part := range j.parts() {
			if _, err := tx.Exec(`UPDATE blocks SET state = $1 WHERE id = $2`, stateGarbage, blockID(j.storage, j.id, part)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM jobs WHERE id = $1`, j.id)
		return err
	})
	if err == nil {
		s.note(ctx, a.ID, j.storage, "Big file cancelled")
		s.wake()
	}
	return err
}

func (s *Store) jobInfo(ctx context.Context, a account, j job) (jobInfo, error) {
	info := jobInfo{ID: j.id, Storage: j.storage, Size: j.size, Games: j.games, Problem: j.problem, State: "sending", Started: time.Unix(j.created, 0).UTC()}
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(games), 0) FROM blocks WHERE account = $1 AND storage = $2 AND kind = 'file' AND seq = 0 AND state = $3`,
		a.ID, j.storage, stateLive).Scan(&info.Sent)
	if err != nil {
		return info, err
	}
	switch {
	case j.paused:
		info.State = "paused"
	case j.checked == j.parts():
		info.State = "finishing" // waits until the storage is in memory
	case j.sent == j.parts():
		info.State = "checking"
	}
	// Sending is most of the work, reading back again the rest.
	info.Percent = (90*j.sent + 9*j.checked) / j.parts()
	u, err := s.usage(ctx, a.ID)
	if err != nil {
		return info, err
	}
	left := j.games - info.Sent - max(0, min(a.Budget-u.Big, s.limits.UserGames-u.Games))
	info.Done = s.now().Add(time.Duration((max(0, left)+a.Budget-1)/max(1, a.Budget)) * day).UTC()
	return info, nil
}

// ---- Worker ----

func (s *Store) wake() {
	select {
	case s.work <- struct{}{}:
	default:
	}
}

type retry struct {
	at       time.Time
	failures int
}

// Work sends big files and deletes unneeded games until the context ends. All
// accounts take turns, one block each.
func (s *Store) Work(ctx context.Context) {
	for ctx.Err() == nil {
		if s.round(ctx) {
			continue
		}
		timer := time.NewTimer(time.Minute)
		select {
		case <-s.work:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
}

// round gives every account with work one turn, and reports whether anything was done.
func (s *Store) round(ctx context.Context) (worked bool) {
	cutoff := s.now().Add(-30 * day).Unix() // the dashboard shows the last weeks
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM usage WHERE at < $1`, cutoff); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM activity WHERE at < $1`, cutoff)
		return err
	}); err != nil {
		log.Printf("tidy the index: %v", err)
		return false
	}
	s.lockAllIdle(ctx)
	s.sweep()
	if err := s.saveAPIUse(ctx); err != nil {
		log.Printf("save API use: %v", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM accounts WHERE token IS NOT NULL AND
		(id IN (SELECT account FROM jobs WHERE paused = 0) OR id IN (SELECT account FROM blocks WHERE state = $1)) ORDER BY id`, stateGarbage)
	if err != nil {
		log.Printf("look for work: %v", err)
		return false
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return false
		}
		s.mu.Lock()
		again := s.retry[id]
		s.mu.Unlock()
		if s.now().Before(again.at) {
			continue
		}
		did, err := s.step(ctx, id)
		if err != nil && ctx.Err() == nil {
			s.stepFailed(ctx, id, again, err)
			continue
		}
		s.mu.Lock()
		delete(s.retry, id)
		s.mu.Unlock()
		worked = worked || did
	}
	return worked
}

// stepFailed waits longer after each failure in a row, and pauses the file after some.
func (s *Store) stepFailed(ctx context.Context, account string, again retry, err error) {
	var e *Error
	switch {
	case errors.Is(err, errRateLimited), errors.Is(err, errPaused):
		again.at = s.now().Add(rateLimitPause) // nobody's fault, so it does not count
	case errors.As(err, &e) && !e.RetryAt.IsZero():
		again.at = e.RetryAt
	default:
		log.Printf("worker: %v", err)
		again.failures++
		again.at = s.now().Add(time.Duration(again.failures*again.failures) * time.Minute)
		if again.failures >= maxFailures || errors.Is(err, errStaged) {
			message := "it stopped after several errors on this server"
			if e != nil {
				message = e.Message
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET paused = 1, problem = $1 WHERE account = $2 AND paused = 0`, message, account); err != nil {
				log.Printf("pause a job: %v", err)
			}
			again.failures = 0
		}
	}
	s.mu.Lock()
	s.retry[account] = again
	s.mu.Unlock()
}

// step does one piece of work for an account.
func (s *Store) step(ctx context.Context, id string) (worked bool, err error) {
	a, err := s.account(ctx, id)
	if err != nil || a.Token == "" || !s.invited(id) {
		return false, err
	}
	if !a.Suspended {
		jobs, err := s.jobs(ctx, `account = $1 AND paused = 0`, id)
		if err != nil {
			return false, err
		}
		if len(jobs) > 0 && jobs[0].checked == jobs[0].parts() {
			if worked, err = s.finish(ctx, a, jobs[0]); worked || err != nil {
				return worked, err
			}
		}
	}
	release, err := s.hold(ctx, id)
	if err != nil {
		return false, err
	}
	defer release()
	var waits error
	if !a.Suspended {
		// Read again: a cancel may have come first.
		jobs, err := s.jobs(ctx, `account = $1 AND paused = 0 AND checked * $2 < length(parts)`, id, partIndex)
		if err != nil {
			return false, err
		}
		if len(jobs) > 0 {
			err := s.sendPart(ctx, a, jobs[0])
			var e *Error
			if err == nil || !errors.As(err, &e) || e.RetryAt.IsZero() {
				return err == nil, err
			}
			waits = err // today's games are used up, but deleting costs none
		}
	}
	var garbage bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM blocks WHERE account = $1 AND state = $2)`, id, stateGarbage).Scan(&garbage); err != nil {
		return false, err
	}
	if garbage {
		return true, s.clean(ctx, a, `true`, garbageStep)
	}
	return false, waits
}

// sendPart sends the next block, or reads the next one back a second time when
// all are sent. The caller holds the account.
func (s *Store) sendPart(ctx context.Context, a account, j job) error {
	n, column := j.sent, "sent"
	if j.sent == j.parts() {
		n, column = j.checked, "checked"
	}
	id := blockID(j.storage, j.id, n)
	offset, length, sum := j.part(n)
	done := func() error {
		return s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`UPDATE blocks SET state = $1 WHERE id = $2`, stateLive, id); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE jobs SET `+column+` = $1, problem = '' WHERE id = $2`, n+1, j.id)
			return err
		})
	}
	// A block in the index may already be on Lichess: this is the second
	// reading, or the server stopped between sending and noting it.
	var study string
	err := s.db.QueryRowContext(ctx, `SELECT study FROM blocks WHERE id = $1`, id).Scan(&study)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		p, err := s.fetch(ctx, a, study, id)
		if now := sha256.Sum256(p.Bytes()); err == nil && string(now[:]) == string(sum) {
			return done()
		}
		if err != nil && !errors.Is(err, errMissing) && !errors.Is(err, errChanged) {
			return err
		}
		// Not there, or not whole. Remove what is, and send it again.
		if _, err := s.db.ExecContext(ctx, `UPDATE blocks SET state = $1 WHERE id = $2`, stateGarbage, id); err != nil {
			return err
		}
		if err := s.clean(ctx, a, `id = $3`, 0, id); err != nil {
			return err
		}
	}
	data, err := s.staging.get(ctx, j.id, offset, length)
	if err != nil {
		return fmt.Errorf("read staged block: %w", err)
	}
	if now := sha256.Sum256(data); string(now[:]) != string(sum) {
		return errStaged
	}
	p, err := codec.Unpack(data)
	if err != nil {
		return errStaged
	}
	b := block{id, p, p.Games(id)}
	if err := s.room(ctx, a, len(b.games), true); err != nil {
		return err
	}
	if _, err := s.place(ctx, a, j.storage, "file", b, 0, true); err != nil {
		return err
	}
	return done()
}

// finish adds a file that is completely on Lichess to the log. That needs the
// key, so it waits until somebody opens the storage or a program uses it.
func (s *Store) finish(ctx context.Context, a account, j job) (bool, error) {
	release, err := s.hold(ctx, a.ID+"/"+j.storage)
	if err != nil {
		return false, err
	}
	defer release()
	st, err := s.loaded(a.ID, j.storage)
	if err != nil {
		return false, nil
	}
	if j, err = s.findJob(ctx, a, j.id); err != nil {
		return false, nil // cancelled meanwhile
	}
	f, err := j.file(st.key)
	if err != nil {
		return false, err
	}
	// Every block on Lichess was compared with the staged one, so checking the
	// staged file checks what is on Lichess.
	data, err := s.staged(ctx, j, st.key)
	if err != nil {
		return false, err
	}
	for n := range j.parts() {
		var study string
		if err := s.db.QueryRowContext(ctx, `SELECT study FROM blocks WHERE id = $1 AND state = $2`, blockID(j.storage, j.id, n), stateLive).Scan(&study); err != nil {
			return false, fmt.Errorf("find block %d: %w", n, err)
		}
		f.studies = append(f.studies, study)
	}
	old := st.state.Load().file(f.Name)
	cancelled := errors.New("cancelled")
	err = s.commitFile(ctx, a, st, f, old, func(tx *sql.Tx, _ uint32) error {
		r, err := tx.Exec(`DELETE FROM jobs WHERE id = $1`, j.id)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, cancelled)
		}
		return nil
	})
	if errors.Is(err, cancelled) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	st.remember(f.id, data)
	s.note(ctx, a.ID, j.storage, "Big file finished, %d bytes in %d games", j.size, j.games)
	if err := s.staging.remove(ctx, j.id); err != nil {
		log.Printf("remove a finished file from staging: %v", err)
	}
	return true, nil
}
