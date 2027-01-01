// Package server keeps SQL databases and files as encrypted chess games in
// Lichess studies, and serves them over HTTP.
package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Limits are explained in docs/plan.md. The operator can change some of them.
type Limits struct {
	AccountBytes int64 // everything in one account
	UserGames    int   // per account in 24 hours
	ServerGames  int   // optional cap for everyone in 24 hours, zero disables it
	Storages     int   // per account
	Requests     int   // API requests per account and minute
}

const (
	MaxFileBytes = 1 << 20

	maxDatabaseBytes = 2 << 20
	maxCommitBytes   = 32 << 10         // of SQL changes, after compression
	directBytes      = 16 << 10         // larger files, after compression, take the slow way
	maxOpenStorages  = 3                // in the dashboard, per account
	maxLoaded        = 16               // in memory for programs only, whole server
	loadedTime       = 15 * time.Minute // without use
	maxNewStudies    = 28               // in 24 hours; Lichess allows 30
	day              = 24 * time.Hour
)

// Config says how to run. PublicURL turns on hosted mode.
type Config struct {
	Dir         string
	DatabaseURL string // PostgreSQL index, or SQLite in Dir when empty
	LichessURL  string
	PublicURL   string
	ProxyHost   string   // exact host used by the reverse proxy to reach this server
	Secret      string   // protects Lichess tokens at rest when hosted
	Allow       []string // restrict hosted sign-in to these usernames when nonempty
	S3          S3Config // staging for big files; a folder in Dir without it
	Limits      Limits
}

// DefaultLimits are the ones docs/plan.md lists.
var DefaultLimits = Limits{AccountBytes: 5 << 20, UserGames: 1000, Storages: 5, Requests: 60}

func (c Config) check() error {
	l := c.Limits
	if l.AccountBytes < 1 || l.UserGames < blockGames || (l.ServerGames != 0 && l.ServerGames < blockGames) || l.Storages < 1 || l.Requests < 1 {
		return fmt.Errorf("the limits are too low: a block takes up to %d games", blockGames)
	}
	if l.UserGames > 1000 {
		return errors.New("Lichess takes at most 1000 games a day from one account")
	}
	if c.PublicURL == "" {
		if c.DatabaseURL != "" || c.ProxyHost != "" {
			return errors.New("DATABASE_URL and CHESSDB_PROXY_HOST require hosted mode")
		}
		return nil
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return errors.New("hosted mode needs the public address as https://NAME, without a path")
	}
	if c.ProxyHost != "" && !proxyHostname.MatchString(c.ProxyHost) {
		return errors.New("CHESSDB_PROXY_HOST must be a bare lowercase hostname")
	}
	if c.DatabaseURL != "" && c.S3 == (S3Config{}) {
		return errors.New("PostgreSQL hosting requires an S3 staging bucket")
	}
	if len(c.Secret) < 32 {
		return errors.New("hosted mode needs a server secret of at least 32 random characters")
	}
	return nil
}

const indexSchema = `
CREATE TABLE IF NOT EXISTS accounts (
	id TEXT PRIMARY KEY, -- Lichess username in lower case
	name TEXT NOT NULL,
	token BLOB, -- sealed, or NULL when disconnected
	accepted INTEGER, -- when the fair-use notice was accepted
	suspended INTEGER NOT NULL DEFAULT 0,
	budget INTEGER, -- games a day for big files, if the user lowered it
	created INTEGER NOT NULL,
	auto_lock INTEGER NOT NULL DEFAULT 0, -- minutes without use until a storage locks itself, 0 for never
	connected INTEGER -- the last sign-in with Lichess
);
CREATE TABLE IF NOT EXISTS sessions (hash BLOB PRIMARY KEY, account TEXT NOT NULL, expires INTEGER NOT NULL, created INTEGER);
CREATE TABLE IF NOT EXISTS storages (
	account TEXT NOT NULL,
	id TEXT NOT NULL, -- fingerprint of the key
	name TEXT NOT NULL,
	created INTEGER NOT NULL,
	seq INTEGER NOT NULL, -- the last commit, and its hash
	head BLOB NOT NULL,
	db_bytes INTEGER NOT NULL,
	log_bytes INTEGER NOT NULL,
	file_bytes INTEGER NOT NULL,
	files INTEGER NOT NULL,
	api_hash BLOB UNIQUE,
	api_box BLOB, -- the storage key, sealed with the API key
	PRIMARY KEY (account, id)
);
-- Every study this app made or recognised. One without a storage is free for the next write.
CREATE TABLE IF NOT EXISTS studies (
	id TEXT PRIMARY KEY,
	account TEXT NOT NULL,
	storage TEXT,
	kind TEXT NOT NULL, -- log or file
	chapters INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS studies_account ON studies (account, kind, storage);
-- A block is a group of games that belong together.
CREATE TABLE IF NOT EXISTS blocks (
	id TEXT PRIMARY KEY,
	account TEXT NOT NULL,
	storage TEXT NOT NULL,
	study TEXT NOT NULL,
	kind TEXT NOT NULL,
	games INTEGER NOT NULL,
	seq INTEGER NOT NULL, -- the commit it belongs to, or 0 for a big file still being sent
	state INTEGER NOT NULL -- 0 not confirmed, 1 live, 2 to be deleted from Lichess
);
CREATE INDEX IF NOT EXISTS blocks_storage ON blocks (account, storage, state);
CREATE INDEX IF NOT EXISTS blocks_study ON blocks (study);
CREATE TABLE IF NOT EXISTS usage (account TEXT NOT NULL, at INTEGER NOT NULL, games INTEGER NOT NULL, studies INTEGER NOT NULL, big INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS usage_at ON usage (at);
CREATE TABLE IF NOT EXISTS api_use (account TEXT NOT NULL, storage TEXT NOT NULL, day INTEGER NOT NULL, requests INTEGER NOT NULL, PRIMARY KEY (account, storage, day));
CREATE TABLE IF NOT EXISTS activity (account TEXT NOT NULL, storage TEXT NOT NULL, at INTEGER NOT NULL, text TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS activity_account ON activity (account, at);
-- Big files on their way to Lichess.
CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY, -- also the ID of the file
	account TEXT NOT NULL,
	storage TEXT NOT NULL,
	meta BLOB NOT NULL, -- name, type and checksum, sealed with the storage key
	size INTEGER NOT NULL,
	parts BLOB NOT NULL, -- length and SHA-256 of each staged block
	games INTEGER NOT NULL,
	sent INTEGER NOT NULL DEFAULT 0,
	checked INTEGER NOT NULL DEFAULT 0,
	paused INTEGER NOT NULL DEFAULT 0,
	problem TEXT NOT NULL DEFAULT '',
	created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_account ON jobs (account);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);`

const indexVersion = 3
const schema = indexSchema + "PRAGMA user_version = 3;"

const (
	statePending = iota
	stateLive
	stateGarbage
)

// Store is the state of one server. The games on Lichess hold user data.
type Store struct {
	db        *sql.DB
	indexLock *sql.Conn
	dir       string
	publicURL string
	proxyHost string
	postgres  bool
	lichess   *lichess
	sealer    sealer
	staging   staging
	limits    Limits
	allow     map[string]bool
	now       func() time.Time

	life     context.Context // ends when the store closes
	end      func()
	loadWait time.Duration // how long a program's request waits for a storage

	work chan struct{} // tells the worker that there is something to do

	mu      sync.Mutex
	logins  map[string]pendingLogin
	open    map[string]*storage // in memory, by account/ID
	loads   map[string]*loading // being read for a program
	turns   map[string]*turn
	retry   map[string]retry // when the worker may try an account again
	windows map[string]*window
	tokens  map[string]unsealed // by account
	apiUse  map[apiDay]int      // not yet in the index
}

// Open opens a data directory.
func Open(c Config) (*Store, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	remote, err := newLichess(c.LichessURL)
	if err != nil {
		return nil, err
	}
	s := &Store{
		dir: c.Dir, publicURL: strings.TrimRight(c.PublicURL, "/"), proxyHost: c.ProxyHost, postgres: c.DatabaseURL != "",
		lichess: remote, sealer: newSealer(c.Secret), limits: c.Limits,
		allow: map[string]bool{}, now: time.Now, work: make(chan struct{}, 1),
		logins: map[string]pendingLogin{}, open: map[string]*storage{}, loads: map[string]*loading{}, loadWait: 25 * time.Second, turns: map[string]*turn{},
		retry: map[string]retry{}, windows: map[string]*window{}, tokens: map[string]unsealed{}, apiUse: map[apiDay]int{},
	}
	s.life, s.end = context.WithCancel(context.Background())
	for _, name := range c.Allow {
		s.allow[strings.ToLower(name)] = true
	}
	if !s.postgres {
		if err := os.MkdirAll(c.Dir, 0o700); err != nil {
			return nil, err
		}
	}
	if s.staging, err = newStaging(c.S3, filepath.Join(c.Dir, "staging")); err != nil {
		return nil, err
	}
	if s.db, err = connectIndex(c.Dir, c.DatabaseURL); err != nil {
		return nil, err
	}
	if s.postgres {
		s.indexLock, err = lockPostgresIndex(s.db)
		if err == nil {
			err = upgradePostgres(s.db)
		}
	} else {
		err = s.upgrade()
	}
	if err == nil {
		// What a stopped server left unconfirmed was never reported as done.
		_, err = s.db.Exec(`UPDATE blocks SET state = $1 WHERE state = $2 AND seq > 0`, stateGarbage, statePending)
	}
	if err != nil {
		if s.indexLock != nil {
			s.indexLock.Close()
		}
		s.db.Close()
		return nil, fmt.Errorf("open index: %w", err)
	}
	s.lichess.allowed = func() error {
		if paused, err := s.Paused(); err != nil || paused {
			return errors.Join(err, errPaused)
		}
		return nil
	}
	return s, nil
}

func openIndex(dir string) (*sql.DB, error) {
	return sql.Open("sqlite", filepath.Join(dir, "index.db")+
		"?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)")
}

// OpenIndex opens only the index, next to a running server, for the operator's
// commands and backups.
func OpenIndex(dir string) (*Store, error) {
	return OpenOperatorIndex(dir, "")
}

func OpenOperatorIndex(dir, databaseURL string) (*Store, error) {
	db, err := connectIndex(dir, databaseURL)
	if err != nil {
		return nil, err
	}
	if databaseURL != "" {
		if err := checkPostgresVersion(db); err != nil {
			db.Close()
			return nil, err
		}
		return &Store{db: db, postgres: true, now: time.Now, end: func() {}}, nil
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != indexVersion {
		db.Close()
		return nil, errors.Join(err, errors.New("start the server once first, it upgrades this folder"))
	}
	return &Store{db: db, dir: dir, staging: folder(filepath.Join(dir, "staging")), now: time.Now, end: func() {}}, nil
}

func (s *Store) Close() error {
	s.end()
	err := s.saveAPIUse(context.Background())
	if s.indexLock != nil {
		err = errors.Join(err, s.indexLock.Close())
	}
	return errors.Join(err, s.db.Close())
}

func (s *Store) pingIndex(ctx context.Context) error {
	if s.indexLock != nil {
		return s.indexLock.PingContext(ctx)
	}
	return s.db.PingContext(ctx)
}

func (s *Store) hosted() bool { return s.publicURL != "" }

func (s *Store) tx(ctx context.Context, change func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := change(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// turn lets one caller at a time work on a name. It exists only while someone wants it.
type turn struct {
	busy  chan struct{}
	users int
}

// hold makes the caller the only one working on a name until it calls release.
// To avoid deadlocks, take a storage before its account.
func (s *Store) hold(ctx context.Context, name string) (release func(), err error) {
	s.mu.Lock()
	t := s.turns[name]
	if t == nil {
		t = &turn{busy: make(chan struct{}, 1)}
		s.turns[name] = t
	}
	t.users++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if t.users--; t.users == 0 {
			delete(s.turns, name)
		}
	}
	select {
	case t.busy <- struct{}{}:
		return func() { <-t.busy; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

func (s *Store) note(ctx context.Context, account, storage, format string, args ...any) {
	// Only a line on the dashboard, so failing to write it is not worth an error.
	s.db.ExecContext(ctx, `INSERT INTO activity (account, storage, at, text) VALUES ($1, $2, $3, $4)`,
		account, storage, s.now().Unix(), strings.Replace(fmt.Sprintf(format, args...), " 1 games", " 1 game", 1))
}

// ---- Limits ----

type usage struct {
	Games   int // in the last 24 hours, by this account
	Big     int // part of Games
	Studies int
	Server  int // games by everyone
}

func (s *Store) usage(ctx context.Context, account string) (u usage, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		coalesce(sum(games) FILTER (WHERE account = $1), 0),
		coalesce(sum(games) FILTER (WHERE account = $1 AND big <> 0), 0),
		coalesce(sum(studies) FILTER (WHERE account = $1), 0),
		coalesce(sum(games), 0) FROM usage WHERE at > $2`, account, s.now().Add(-day).Unix()).
		Scan(&u.Games, &u.Big, &u.Studies, &u.Server)
	return u, err
}

// freeAt says when enough games of the last 24 hours are old enough.
// A condition picks which games count.
func (s *Store) freeAt(ctx context.Context, need int, condition string, args ...any) (time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, games FROM usage WHERE at > $1 AND `+condition+` ORDER BY at`,
		append([]any{s.now().Add(-day).Unix()}, args...)...)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	at := s.now().Unix()
	for need > 0 && rows.Next() {
		var games int
		if err := rows.Scan(&at, &games); err != nil {
			return time.Time{}, err
		}
		need -= games
	}
	return time.Unix(at, 0).Add(day), rows.Err()
}

// room refuses to send more games than the limits allow today.
func (s *Store) room(ctx context.Context, a account, games int, big bool) error {
	u, err := s.usage(ctx, a.ID)
	if err != nil {
		return err
	}
	for _, l := range []struct {
		used, limit int
		who, sql    string
		args        []any
		on          bool
	}{
		{u.Games, s.limits.UserGames, "your account", `account = $2`, []any{a.ID}, true},
		{u.Big, a.Budget, "big files in your account", `account = $2 AND big <> 0`, []any{a.ID}, big},
		{u.Server, s.limits.ServerGames, "this whole server", `true`, nil, s.limits.ServerGames > 0},
	} {
		if !l.on || l.used+games <= l.limit {
			continue
		}
		if games > l.limit {
			return &Error{Status: http.StatusRequestEntityTooLarge, Code: "daily_limit", Message: fmt.Sprintf("this needs %d games, more than %s may send in a day (%d)", games, l.who, l.limit)}
		}
		at, err := s.freeAt(ctx, l.used+games-l.limit, l.sql, l.args...)
		if err != nil {
			return err
		}
		return &Error{Status: http.StatusTooManyRequests, Code: "daily_limit", RetryAt: at, Message: fmt.Sprintf("this needs %d games, and %s has %d of %d left today. There is room again at %s",
			games, l.who, max(0, l.limit-l.used), l.limit, at.UTC().Format("2006-01-02 15:04 UTC"))}
	}
	return nil
}

// space returns the bytes an account uses: files at their original size, files
// on their way, databases and their history.
func (s *Store) space(ctx context.Context, account string) (used int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		(SELECT coalesce(sum(db_bytes + log_bytes + file_bytes), 0) FROM storages WHERE account = $1) +
		(SELECT coalesce(sum(size), 0) FROM jobs WHERE account = $1)`, account).Scan(&used)
	return used, err
}

// fits refuses to grow an account over its limit. The caller holds the account.
func (s *Store) fits(ctx context.Context, account string, grow int64) error {
	used, err := s.space(ctx, account)
	if err != nil || grow <= 0 || used+grow <= s.limits.AccountBytes {
		return err
	}
	return &Error{Status: http.StatusRequestEntityTooLarge, Code: "account_full", Message: fmt.Sprintf("your account has %d of %d bytes in use and %d free, and this needs %d. Delete files or storages to make room",
		used, s.limits.AccountBytes, max(0, s.limits.AccountBytes-used), grow)}
}

type window struct {
	start time.Time
	count int
}

// perMinute counts something and refuses it over a limit. The caller holds s.mu.
func (s *Store) perMinute(name string, limit int, what string) error {
	now := s.now()
	w := s.windows[name]
	if w == nil || now.Sub(w.start) >= time.Minute {
		w = &window{start: now}
		s.windows[name] = w
	}
	if w.count++; w.count > limit {
		return &Error{Status: http.StatusTooManyRequests, RetryAt: w.start.Add(time.Minute), Message: fmt.Sprintf("more than %d %s in a minute", limit, what)}
	}
	return nil
}

type apiDay struct {
	account, storage string
	day              int64
}

// countRequest limits how often an account's programs may call the API. The
// totals are saved by the worker, because waiting for the disk took longer
// than the request itself.
func (s *Store) countRequest(account, storage string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.perMinute("api/"+account, s.limits.Requests, "API requests"); err != nil {
		return err
	}
	s.apiUse[apiDay{account, storage, s.now().Unix() / 86400}]++
	return nil
}

func (s *Store) saveAPIUse(ctx context.Context) error {
	s.mu.Lock()
	use := s.apiUse
	s.apiUse = map[apiDay]int{}
	s.mu.Unlock()
	if len(use) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for d, n := range use {
			if _, err := tx.Exec(`INSERT INTO api_use SELECT account, id, $1, $2 FROM storages WHERE account = $3 AND id = $4
				ON CONFLICT (account, storage, day) DO UPDATE SET requests = api_use.requests + excluded.requests`, d.day, n, d.account, d.storage); err != nil {
				return err
			}
		}
		return nil
	})
}

// mayRead limits how often an account makes this server read from Lichess.
func (s *Store) mayRead(a account) error {
	if a.Token == "" {
		return errNotConnected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.perMinute("read/"+a.ID, s.limits.Requests, "reads from Lichess")
}

// ---- For the operator ----

func (s *Store) Paused() (paused bool, err error) {
	const query = `SELECT EXISTS (SELECT 1 FROM settings WHERE key = 'paused')`
	if s.indexLock != nil {
		// Use the lock-owning connection before any Lichess request. A writer
		// whose connection was lost must not continue using the general pool.
		ctx, cancel := context.WithTimeout(s.life, 10*time.Second)
		defer cancel()
		err = s.indexLock.QueryRowContext(ctx, query).Scan(&paused)
	} else {
		err = s.db.QueryRow(query).Scan(&paused)
	}
	return paused, err
}

// Pause stops or allows all traffic to Lichess, also for a running server.
func (s *Store) Pause(on bool) error {
	query := `DELETE FROM settings WHERE key = 'paused'`
	if on {
		query = `INSERT INTO settings VALUES ('paused', '1') ON CONFLICT (key) DO NOTHING`
	}
	_, err := s.db.Exec(query)
	return err
}

// Suspend takes away or gives back an account's right to write.
func (s *Store) Suspend(name string, on bool) error {
	r, err := s.db.Exec(`UPDATE accounts SET suspended = $1 WHERE id = $2`, flagInt(on), strings.ToLower(name))
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, fmt.Errorf("no account named %s", name))
	}
	return nil
}

// Users lists the accounts with their use, for the operator.
func (s *Store) Users() ([]string, error) {
	rows, err := s.db.Query(`SELECT a.name, a.suspended,
		(SELECT coalesce(sum(games), 0) FROM usage u WHERE u.account = a.id AND at > $1),
		(SELECT coalesce(sum(db_bytes + log_bytes + file_bytes), 0) FROM storages s WHERE s.account = a.id)
		FROM accounts a ORDER BY a.id`, s.now().Add(-day).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var name string
		var suspended bool
		var games, size int
		if err := rows.Scan(&name, &suspended, &games, &size); err != nil {
			return nil, err
		}
		line := fmt.Sprintf("%s: %d games in 24 hours, %d bytes", name, games, size)
		if suspended {
			line += ", suspended"
		}
		lines = append(lines, line)
	}
	return lines, rows.Err()
}

// Backup copies the index into a new directory that works as a data directory.
// Lichess tokens and sessions are left out. The data itself is on Lichess.
func (s *Store) Backup(dest string) error {
	if s.postgres {
		return s.backupPostgres(dest)
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	file := filepath.Join(dest, "index.db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, file); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", file+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		return err
	}
	// VACUUM, or the deleted secrets would stay in unused pages of the file.
	_, err = db.Exec(`UPDATE accounts SET token = NULL; DELETE FROM sessions; VACUUM`)
	if err = errors.Join(err, db.Close()); err != nil {
		return err
	}
	if folder, ok := s.staging.(folder); ok {
		if err := os.CopyFS(filepath.Join(dest, "staging"), os.DirFS(string(folder))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
