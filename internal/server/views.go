package server

import (
	"context"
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
	APIRequests int       `json:"apiRequests"` // today, UTC
	Warning     string    `json:"warning,omitempty"`
	Studies     []string  `json:"studies,omitempty"`
}

func (s *Store) storageViews(ctx context.Context, a account, id string) ([]storageView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.name, s.created, s.seq, s.files, s.db_bytes, s.log_bytes, s.file_bytes, s.api_hash IS NOT NULL,
		(SELECT coalesce(sum(size), 0) FROM jobs j WHERE j.account = s.account AND j.storage = s.id),
		(SELECT coalesce(sum(games), 0) FROM blocks b WHERE b.account = s.account AND b.storage = s.id AND b.state = ?1),
		(SELECT coalesce(sum(requests), 0) FROM api_use u WHERE u.account = s.account AND u.storage = s.id AND u.day = ?2)
		FROM storages s WHERE s.account = ?3 AND (?4 = '' OR s.id = ?4) ORDER BY s.created, s.name`,
		stateLive, s.now().Unix()/86400, a.ID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []storageView{}
	for rows.Next() {
		var v storageView
		var created int64
		if err := rows.Scan(&v.ID, &v.Name, &created, &v.Commits, &v.Files, &v.Database, &v.History, &v.FileBytes, &v.APIKey,
			&v.Waiting, &v.Games, &v.APIRequests); err != nil {
			return nil, err
		}
		v.Created = time.Unix(created, 0).UTC()
		s.mu.Lock()
		v.APIRequests += s.apiUse[apiDay{a.ID, v.ID, s.now().Unix() / 86400}]
		s.mu.Unlock()
		if st, err := s.opened(a.ID, v.ID); err == nil {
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
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT study FROM blocks WHERE account = ? AND storage = ? AND state = ? ORDER BY study`, a.ID, id, stateLive)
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
	jobs, err := s.jobs(ctx, `account = ?`, a.ID)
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
	rows, err := s.db.QueryContext(ctx, `SELECT date(at, 'unixepoch') AS day, sum(games) FROM usage WHERE account = ? AND at > ? GROUP BY day ORDER BY day`,
		a.ID, s.now().Add(-14*day).Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d perDay
		if err := rows.Scan(&d.Day, &d.Games); err != nil {
			return err
		}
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
	events, err := s.db.QueryContext(ctx, `SELECT at, storage, text FROM activity WHERE account = ? ORDER BY rowid DESC LIMIT 12`, a.ID)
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
	var garbage, old int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT coalesce(sum(games), 0) FROM blocks WHERE account = ?1 AND state = ?2), (SELECT count(*) FROM old_values WHERE account = ?1)`,
		a.ID, stateGarbage).Scan(&garbage, &old); err != nil {
		return err
	}
	out["connected"] = a.Token != ""
	out["user"], out["accepted"], out["suspended"] = a.Name, a.Accepted, a.Suspended
	out["storages"], out["jobs"], out["activity"], out["history"] = storages, infos, activity, history
	out["oldValues"], out["gamesToDelete"] = old, garbage
	out["lichess"] = s.lichess.base
	if at := s.lichess.blockedUntil.Load(); at > s.now().UnixNano() {
		out["waitingUntil"] = time.Unix(0, at).UTC()
	}
	use := map[string]any{"games": u.Games, "bigGames": u.Big, "studies": u.Studies, "serverGames": u.Server, "bytes": used}
	if u.Games > 0 {
		if use["nextFree"], err = s.freeAt(ctx, 1, `account = ?`, a.ID); err != nil {
			return err
		}
	}
	out["usage"] = use
	out["limits"] = map[string]any{
		"games": s.limits.UserGames, "bigGames": a.Budget, "maxBigGames": s.limits.BigGames, "studies": maxNewStudies, "serverGames": s.limits.ServerGames,
		"bytes": s.limits.AccountBytes, "file": MaxFileBytes, "direct": directBytes, "database": maxDatabaseBytes,
		"storages": s.limits.Storages, "openStorages": maxOpenStorages, "requests": s.limits.Requests,
	}
	return nil
}
