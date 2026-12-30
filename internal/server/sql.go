package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/SayanNnd/Chess-DB/internal/memdb"
)

const sqlTime = 5 * time.Second

// sqlSlots keeps a crowd of queries from using all memory.
var sqlSlots = make(chan struct{}, max(2, runtime.GOMAXPROCS(0)))

type statement struct {
	SQL    string  `json:"sql"`
	Params []param `json:"params"`
}

type sqlRequest struct {
	statement
	Statements []statement `json:"statements"` // several in one commit
	At         uint32      `json:"at"`         // read the database as it was after this commit
}

type sqlReply struct {
	Results []memdb.Result `json:"results"`
	Commit  uint32         `json:"commit,omitempty"` // the commit that a write made
	Games   int            `json:"games"`
	Millis  float64        `json:"ms"`
}

// param is a JSON value for SQL. Bytes travel as {"base64": "..."}.
type param struct{ value any }

func (p *param) UnmarshalJSON(b []byte) error {
	switch text := string(b); {
	case text == "null":
		p.value = nil
	case text == "true":
		p.value = int64(1)
	case text == "false":
		p.value = int64(0)
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		p.value = s
	case b[0] == '{':
		var blob struct{ Base64 *string }
		if err := json.Unmarshal(b, &blob); err != nil {
			return err
		}
		if blob.Base64 == nil {
			return errors.New(`an object as a parameter must be {"base64": "..."}`)
		}
		data, err := base64.StdEncoding.DecodeString(*blob.Base64)
		if err != nil {
			return err
		}
		p.value = data
	case b[0] == '[':
		return errors.New("a list cannot be a parameter")
	case !strings.ContainsAny(text, ".eE"):
		var n int64
		if err := json.Unmarshal(b, &n); err != nil {
			return errors.New("an integer does not fit in 64 bits")
		}
		p.value = n
	default:
		var f float64
		if err := json.Unmarshal(b, &f); err != nil {
			return err
		}
		p.value = f
	}
	return nil
}

func runSQL(ctx context.Context, image []byte, statements []memdb.Statement) ([]memdb.Result, []byte, error) {
	select {
	case sqlSlots <- struct{}{}:
		defer func() { <-sqlSlots }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, sqlTime)
	defer cancel()
	results, after, err := memdb.Run(ctx, image, statements, maxDatabaseBytes)
	if err != nil {
		return nil, nil, &Error{Status: http.StatusBadRequest, Message: err.Error()}
	}
	for _, r := range results {
		for _, row := range r.Rows {
			for i, v := range row {
				if b, ok := v.([]byte); ok {
					row[i] = map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}
				}
			}
		}
	}
	return results, after, nil
}

// SQL runs a request as one transaction. Reads touch nothing else. A write
// becomes one commit, and is only visible once that is on Lichess.
func (s *Store) SQL(ctx context.Context, a account, id string, q sqlRequest) (reply sqlReply, err error) {
	start := time.Now()
	defer func() { reply.Millis = float64(time.Since(start).Microseconds()) / 1000 }()
	st, err := s.opened(a.ID, id)
	if err != nil {
		return reply, err
	}
	if q.SQL != "" {
		q.Statements = append(q.Statements, q.statement)
	}
	var statements []memdb.Statement
	var text []string
	for _, x := range q.Statements {
		params := make([]any, len(x.Params))
		for i, p := range x.Params {
			params[i] = p.value
		}
		statements = append(statements, memdb.Statement{SQL: x.SQL, Params: params})
		text = append(text, strings.Join(strings.Fields(x.SQL), " "))
	}
	if len(statements) == 0 {
		return reply, &Error{Status: http.StatusBadRequest, Message: "there is no SQL in this request"}
	}
	if q.At > 0 {
		image, err := s.imageAt(st, q.At)
		if err != nil {
			return reply, err
		}
		results, after, err := runSQL(ctx, image, statements)
		if err == nil && !same(image, after) {
			return reply, &Error{Status: http.StatusBadRequest, Message: "an earlier version is read only. Restore it to change it"}
		}
		reply.Results = results
		return reply, err
	}

	// Most requests only read, so run without waiting for writers first.
	before := st.state.Load()
	results, after, err := runSQL(ctx, before.image, statements)
	if err != nil || same(before.image, after) {
		reply.Results = results
		return reply, err
	}
	if err := a.mayWrite(); err != nil {
		return reply, err
	}
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return reply, err
	}
	defer release()
	if _, err := s.opened(a.ID, id); err != nil { // locked or deleted meanwhile
		return reply, err
	}
	if now := st.state.Load(); !same(now.image, before.image) {
		before = now
		if results, after, err = runSQL(ctx, before.image, statements); err != nil || same(before.image, after) {
			reply.Results = results
			return reply, err
		}
	}
	c, err := s.commit(ctx, a, st, kindSQL, sqlBody(before.image, after, 0, strings.Join(text, "; ")), nil)
	if err != nil {
		return reply, err
	}
	s.note(ctx, a.ID, id, "SQL commit %d, %d games", c.Seq, c.Games)
	reply.Results, reply.Commit, reply.Games = results, c.Seq, c.Games
	return reply, nil
}

// same reports whether two images are the same memory. Images never change in place.
func same(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// imageAt rebuilds the database as it was after a commit.
func (s *Store) imageAt(st *storage, seq uint32) ([]byte, error) {
	now := st.state.Load()
	if seq < 1 || int(seq) > len(now.history) {
		return nil, &Error{Status: http.StatusNotFound, Message: fmt.Sprintf("there is no commit %d", seq)}
	}
	var image []byte
	for _, c := range now.history[:seq] {
		if c.packed == nil {
			continue
		}
		raw, err := expand(c.packed)
		if err != nil {
			return nil, err
		}
		r := &reader{b: raw}
		r.take(21 + 8 + 4)
		r.string()
		if image, err = readPages(r, image); err != nil {
			return nil, err
		}
	}
	return image, nil
}

// restore makes the database what it was after an earlier commit, by adding a new one.
func (s *Store) restore(ctx context.Context, a account, id string, seq uint32) (c commit, err error) {
	if err := a.mayWrite(); err != nil {
		return c, err
	}
	release, err := s.hold(ctx, a.ID+"/"+id)
	if err != nil {
		return c, err
	}
	defer release()
	st, err := s.opened(a.ID, id)
	if err != nil {
		return c, err
	}
	image, err := s.imageAt(st, seq)
	if err != nil {
		return c, err
	}
	now := st.state.Load().image
	if string(image) == string(now) {
		return c, &Error{Status: http.StatusConflict, Message: "the database is already the same as after that commit"}
	}
	c, err = s.commit(ctx, a, st, kindSQL, sqlBody(now, image, seq, fmt.Sprintf("Restored commit %d", seq)), nil)
	if err == nil {
		s.note(ctx, a.ID, id, "Commit %d restored as commit %d, %d games", seq, c.Seq, c.Games)
	}
	return c, err
}

type tableInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // table, view, index or trigger
	SQL     string `json:"sql"`
	Table   string `json:"table"`
	Rows    *int64 `json:"rows,omitempty"`
	Columns []any  `json:"columns,omitempty"`
}

// tables describes the schema for the dashboard.
func (s *Store) tables(ctx context.Context, a account, id string, at uint32) ([]tableInfo, error) {
	st, err := s.opened(a.ID, id)
	if err != nil {
		return nil, err
	}
	image := st.state.Load().image
	if at > 0 {
		if image, err = s.imageAt(st, at); err != nil {
			return nil, err
		}
	}
	list := []tableInfo{}
	if len(image) == 0 {
		return list, nil
	}
	results, _, err := runSQL(ctx, image, []memdb.Statement{{SQL: `SELECT name, type, coalesce(sql, ''), tbl_name FROM sqlite_schema
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY type <> 'table', name`}})
	if err != nil {
		return nil, err
	}
	for _, row := range results[0].Rows {
		t := tableInfo{Name: fmt.Sprint(row[0]), Type: fmt.Sprint(row[1]), SQL: fmt.Sprint(row[2]), Table: fmt.Sprint(row[3])}
		if t.Type == "table" || t.Type == "view" {
			quoted := `"` + strings.ReplaceAll(t.Name, `"`, `""`) + `"`
			if info, _, err := runSQL(ctx, image, []memdb.Statement{{SQL: `SELECT name, type, "notnull", pk FROM pragma_table_xinfo(?)`, Params: []any{t.Name}}}); err == nil {
				for _, c := range info[0].Rows {
					t.Columns = append(t.Columns, map[string]any{"name": c[0], "type": c[1], "notNull": c[2] != int64(0), "key": c[3] != int64(0)})
				}
			}
			// A view can be slow or broken, so only tables are counted.
			if t.Type == "table" {
				if count, _, err := runSQL(ctx, image, []memdb.Statement{{SQL: `SELECT count(*) FROM ` + quoted}}); err == nil {
					n, _ := count[0].Rows[0][0].(int64)
					t.Rows = &n
				}
			}
		}
		list = append(list, t)
	}
	return list, nil
}
