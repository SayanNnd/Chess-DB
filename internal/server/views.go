package server

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// What the dashboard shows. Every number is counted from the index.

type storageView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Created     time.Time `json:"created"`
	Open        bool      `json:"open"`
	Commits     int       `json:"commits"`
	Files       int       `json:"files"`
	Games       int       `json:"games"`
	Database    int64     `json:"databaseBytes"`
	History     int64     `json:"historyBytes"`
	FileBytes   int64     `json:"fileBytes"`
	Waiting     int64     `json:"waitingBytes"`
	APIKey      bool      `json:"apiKey"`
	OldAPIKey   bool      `json:"oldApiKey"`   // needs the open storage once to work on its own
	APIRequests int       `json:"apiRequests"` // today, UTC
	Warning     string    `json:"warning,omitempty"`
	Studies     []string  `json:"studies,omitempty"`
}

func (s *Store) storageViews(ctx context.Context, a account, id string) ([]storageView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.name, s.created, s.seq, s.files, s.db_bytes, s.log_bytes, s.file_bytes, s.api_hash IS NOT NULL, s.api_hash IS NOT NULL AND s.api_box IS NULL,
		(SELECT coalesce(sum(size), 0) FROM jobs j WHERE j.account = s.account AND j.storage = s.id),
		(SELECT coalesce(sum(games), 0) FROM blocks b WHERE b.account = s.account AND b.storage = s.id AND b.state = $1),
		(SELECT coalesce(sum(requests), 0) FROM api_use u WHERE u.account = s.account AND u.storage = s.id AND u.day = $2)
		FROM storages s WHERE s.account = $3 AND ($4 = '' OR s.id = $4) ORDER BY s.created, s.name`,
		stateLive, s.now().Unix()/86400, a.ID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []storageView{}
	for rows.Next() {
		var v storageView
		var created int64
		if err := rows.Scan(&v.ID, &v.Name, &created, &v.Commits, &v.Files, &v.Database, &v.History, &v.FileBytes, &v.APIKey, &v.OldAPIKey,
			&v.Waiting, &v.Games, &v.APIRequests); err != nil {
			return nil, err
		}
		v.Created = time.Unix(created, 0).UTC()
		s.mu.Lock()
		v.APIRequests += s.apiUse[apiDay{a.ID, v.ID, s.now().Unix() / 86400}]
		s.mu.Unlock()
		if st, ok := s.opened(a.ID, v.ID); ok {
			v.Open, v.Warning = true, st.warning
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) storageView(ctx context.Context, a account, id string) (storageView, error) {
	list, err := s.storageViews(ctx, a, id)
	if err != nil {
		return storageView{}, err
	}
	if len(list) == 0 {
		return storageView{}, errNotFound
	}
	v := list[0]
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT study FROM blocks WHERE account = $1 AND storage = $2 AND state = $3 ORDER BY study`, a.ID, id, stateLive)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var study string
		if err := rows.Scan(&study); err != nil {
			return v, err
		}
		v.Studies = append(v.Studies, s.lichess.base+"/study/"+study)
	}
	return v, rows.Err()
}

// dashboard fills in what the overview shows.
func (s *Store) dashboard(ctx context.Context, a account, out map[string]any) error {
	s.lockIdle(a)
	storages, err := s.storageViews(ctx, a, "")
	if err != nil {
		return err
	}
	used, err := s.space(ctx, a.ID)
	if err != nil {
		return err
	}
	u, err := s.usage(ctx, a.ID)
	if err != nil {
		return err
	}
	jobs, err := s.jobs(ctx, `account = $1`, a.ID)
	if err != nil {
		return err
	}
	infos := []jobInfo{}
	for _, j := range jobs {
		info, err := s.jobInfo(ctx, a, j)
		if err != nil {
			return err
		}
		infos = append(infos, info)
	}
	type perDay struct {
		Day   string `json:"day"`
		Games int    `json:"games"`
	}
	history := []perDay{}
	rows, err := s.db.QueryContext(ctx, `SELECT at / 86400 AS day, sum(games) FROM usage WHERE account = $1 AND at > $2 GROUP BY day ORDER BY day`,
		a.ID, s.now().Add(-14*day).Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d perDay
		var day int64
		if err := rows.Scan(&day, &d.Games); err != nil {
			return err
		}
		d.Day = time.Unix(day*86400, 0).UTC().Format(time.DateOnly)
		history = append(history, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	type event struct {
		At      time.Time `json:"at"`
		Storage string    `json:"storage"`
		Text    string    `json:"text"`
	}
	activity := []event{}
	events, err := s.db.QueryContext(ctx, `SELECT at, storage, text FROM activity WHERE account = $1 ORDER BY rowid DESC LIMIT 12`, a.ID)
	if err != nil {
		return err
	}
	defer events.Close()
	for events.Next() {
		var e event
		var at int64
		if err := events.Scan(&at, &e.Storage, &e.Text); err != nil {
			return err
		}
		e.At = time.Unix(at, 0).UTC()
		activity = append(activity, e)
	}
	if err := events.Err(); err != nil {
		return err
	}
	var garbage int
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(games), 0) FROM blocks WHERE account = $1 AND state = $2`,
		a.ID, stateGarbage).Scan(&garbage); err != nil {
		return err
	}
	out["connected"] = a.Token != ""
	out["user"], out["accepted"], out["suspended"] = a.Name, a.Accepted, a.Suspended
	out["storages"], out["jobs"], out["activity"], out["history"] = storages, infos, activity, history
	out["gamesToDelete"], out["autoLock"] = garbage, a.AutoLock
	out["lichess"] = s.lichess.base
	if at := s.lichess.blockedUntil.Load(); at > s.now().UnixNano() {
		out["waitingUntil"] = time.Unix(0, at).UTC()
	}
	use := map[string]any{"games": u.Games, "bigGames": u.Big, "studies": u.Studies, "serverGames": u.Server, "bytes": used}
	if u.Games > 0 {
		if use["nextFree"], err = s.freeAt(ctx, 1, `account = $2`, a.ID); err != nil {
			return err
		}
	}
	out["usage"] = use
	out["limits"] = map[string]any{
		"games": s.limits.UserGames, "bigGames": a.Budget, "maxBigGames": s.limits.UserGames, "studies": maxNewStudies, "serverGames": s.limits.ServerGames,
		"bytes": s.limits.AccountBytes, "file": MaxFileBytes, "direct": directBytes, "database": maxDatabaseBytes,
		"storages": s.limits.Storages, "openStorages": maxOpenStorages, "requests": s.limits.Requests,
	}
	return nil
}

type sessionView struct {
	Started *time.Time `json:"started,omitempty"` // unknown for sessions of earlier versions
	Expires time.Time  `json:"expires"`
	Current bool       `json:"current"`
}

type accountView struct {
	User        string        `json:"user"`
	Profile     string        `json:"profile"`
	Permissions []string      `json:"permissions"`
	Since       time.Time     `json:"since"` // first seen by this server
	Connected   *time.Time    `json:"connected,omitempty"`
	Accepted    *time.Time    `json:"accepted,omitempty"`
	Sessions    []sessionView `json:"sessions,omitempty"`
}

// accountView is for the account page. A session secret marks the current one.
func (s *Store) accountView(ctx context.Context, a account, session string) (accountView, error) {
	v := accountView{User: a.Name, Profile: s.lichess.base + "/@/" + a.Name, Permissions: strings.Fields(lichessScope)}
	unix := func(at sql.NullInt64) *time.Time {
		if !at.Valid {
			return nil
		}
		t := time.Unix(at.Int64, 0).UTC()
		return &t
	}
	var created int64
	var connected, accepted sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT created, connected, accepted FROM accounts WHERE id = $1`, a.ID).Scan(&created, &connected, &accepted); err != nil {
		return v, err
	}
	v.Since, v.Connected, v.Accepted = time.Unix(created, 0).UTC(), unix(connected), unix(accepted)
	rows, err := s.db.QueryContext(ctx, `SELECT created, expires, hash = $1 FROM sessions WHERE account = $2 AND expires > $3 ORDER BY expires DESC`,
		hash(session), a.ID, s.now().Unix())
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var started sql.NullInt64
		var expires int64
		var one sessionView
		if err := rows.Scan(&started, &expires, &one.Current); err != nil {
			return v, err
		}
		one.Started, one.Expires = unix(started), time.Unix(expires, 0).UTC()
		v.Sessions = append(v.Sessions, one)
	}
	return v, rows.Err()
}
