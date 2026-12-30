// Package memdb runs SQL on a SQLite database that exists only as bytes in
// memory. It calls the SQLite library below the database/sql driver, because
// the driver rewrites date columns, returns one result per script, and cannot
// stop a query that runs on between two rows.
package memdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"modernc.org/libc"
	"modernc.org/libc/sys/types"
	sqlite "modernc.org/sqlite/lib"
)

const (
	PageSize = 1024

	maxRows        = 1000
	maxResultBytes = 1 << 20
	maxSQLBytes    = 256 << 10
	// heapLimit is for all SQLite work in this process.
	heapLimit = 128 << 20
)

// ErrTime means that the context ended before the SQL did.
var ErrTime = errors.New("the SQL took too long and was stopped")

type Statement struct {
	SQL    string
	Params []any // nil, int64, float64, string or []byte
}

// Result is what one SQL statement returned.
type Result struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated,omitempty"` // more rows exist than were read
	Changes   int64    `json:"changes"`
	LastID    int64    `json:"lastInsertId,omitempty"`
}

var configured bool

func init() {
	// Without memory statistics SQLite ignores the heap limit. This works only
	// before the first database is opened.
	tls := libc.NewTLS()
	defer tls.Close()
	args := libc.Xmalloc(tls, types.Size_t(16))
	defer libc.Xfree(tls, args)
	configured = sqlite.Xsqlite3_config(tls, sqlite.SQLITE_CONFIG_MEMSTATUS, libc.VaList(args, int32(1), uintptr(0))) == sqlite.SQLITE_OK
}

// ptr is for memory that SQLite allocated, which the garbage collector never moves.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func funcPointer[T any](f T) uintptr { return *(*uintptr)(unsafe.Pointer(&struct{ f T }{f})) }

type db struct {
	tls      *libc.TLS
	h        uintptr
	slot     uintptr   // 16 bytes for output parameters
	bound    []uintptr // memory of the current parameters
	stop     *int32
	budget   int // bytes of results left
	readOnly bool
	changed  bool
}

func (d *db) err() error {
	msg := libc.GoString(sqlite.Xsqlite3_errmsg(d.tls, d.h))
	switch code := sqlite.Xsqlite3_errcode(d.tls, d.h); code {
	case sqlite.SQLITE_INTERRUPT:
		return ErrTime
	case sqlite.SQLITE_FULL:
		return errors.New("the database has reached its size limit")
	case sqlite.SQLITE_NOMEM:
		return errors.New("the SQL needs too much memory")
	case sqlite.SQLITE_AUTH:
		return fmt.Errorf("%s: this statement is not available here", msg)
	}
	return errors.New(msg)
}

func open(image []byte, maxBytes int) (*db, error) {
	d := &db{tls: libc.NewTLS(), budget: maxResultBytes}
	d.slot = libc.Xmalloc(d.tls, types.Size_t(16))
	name, err := libc.CString(":memory:")
	if err != nil || d.slot == 0 {
		return nil, errors.New("out of memory")
	}
	defer libc.Xfree(d.tls, name)
	rc := sqlite.Xsqlite3_open_v2(d.tls, name, d.slot, sqlite.SQLITE_OPEN_READWRITE|sqlite.SQLITE_OPEN_CREATE|sqlite.SQLITE_OPEN_NOMUTEX, 0)
	d.h = *(*uintptr)(ptr(d.slot))
	if rc != sqlite.SQLITE_OK {
		d.close()
		return nil, errors.New("could not open a database in memory")
	}
	if len(image) > 0 {
		buf := sqlite.Xsqlite3_malloc64(d.tls, uint64(len(image)))
		if buf == 0 {
			d.close()
			return nil, errors.New("out of memory")
		}
		copy(unsafe.Slice((*byte)(ptr(buf)), len(image)), image)
		n := int64(len(image))
		if sqlite.Xsqlite3_deserialize(d.tls, d.h, sqlite.Xsqlite3_db_name(d.tls, d.h, 0), buf, n, n,
			sqlite.SQLITE_DESERIALIZE_RESIZEABLE|sqlite.SQLITE_DESERIALIZE_FREEONCLOSE) != sqlite.SQLITE_OK {
			err := d.err()
			d.close()
			return nil, err
		}
	}
	for _, id := range []int32{sqlite.SQLITE_DBCONFIG_DEFENSIVE} {
		sqlite.Xsqlite3_db_config(d.tls, d.h, id, libc.VaList(d.slot, int32(1), uintptr(0)))
	}
	for id, n := range map[int32]int32{
		sqlite.SQLITE_LIMIT_LENGTH:              int32(maxBytes),
		sqlite.SQLITE_LIMIT_SQL_LENGTH:          maxSQLBytes,
		sqlite.SQLITE_LIMIT_ATTACHED:            0,
		sqlite.SQLITE_LIMIT_LIKE_PATTERN_LENGTH: 1000,
		sqlite.SQLITE_LIMIT_TRIGGER_DEPTH:       100,
		sqlite.SQLITE_LIMIT_WORKER_THREADS:      0,
	} {
		sqlite.Xsqlite3_limit(d.tls, d.h, id, n)
	}
	// Sorting and rollback must not write files, which would hold plain text.
	if _, err := d.script(Statement{SQL: fmt.Sprintf(`PRAGMA page_size=%d; PRAGMA max_page_count=%d; PRAGMA temp_store=memory;
		PRAGMA journal_mode=memory; PRAGMA foreign_keys=on; PRAGMA trusted_schema=off; PRAGMA hard_heap_limit=%d;`,
		PageSize, maxBytes/PageSize, heapLimit)}); err != nil {
		d.close()
		return nil, err
	}
	d.changed, d.budget = false, maxResultBytes
	return d, nil
}

func (d *db) close() {
	d.unbind()
	sqlite.Xsqlite3_close_v2(d.tls, d.h)
	libc.Xfree(d.tls, d.slot)
	d.tls.Close()
}

func (d *db) unbind() {
	for _, p := range d.bound {
		libc.Xfree(d.tls, p)
	}
	d.bound = d.bound[:0]
}

func progress(_ *libc.TLS, stop uintptr) int32 { return atomic.LoadInt32((*int32)(ptr(stop))) }

// readablePragmas only report. Every other one is refused.
var readablePragmas = map[string]bool{
	"table_info": true, "table_xinfo": true, "table_list": true, "index_list": true, "index_info": true, "index_xinfo": true,
	"foreign_key_list": true, "foreign_key_check": true, "integrity_check": true, "quick_check": true,
	"function_list": true, "collation_list": true, "pragma_list": true, "compile_options": true, "optimize": true,
	"page_count": true, "page_size": true, "freelist_count": true, "encoding": true, "schema_version": true,
	"user_version": true, "application_id": true, "data_version": true, "foreign_keys": true, // full text search reads data_version
}

func authorize(_ *libc.TLS, _ uintptr, action int32, z1, z2, _, _ uintptr) int32 {
	arg := func(p uintptr) string {
		if p == 0 {
			return ""
		}
		return strings.ToLower(libc.GoString(p))
	}
	denied := false
	switch action {
	case sqlite.SQLITE_ATTACH, sqlite.SQLITE_DETACH, sqlite.SQLITE_TRANSACTION, sqlite.SQLITE_SAVEPOINT:
		denied = true
	case sqlite.SQLITE_PRAGMA:
		// These two are ordinary data and may be set, the others only read.
		name, setting := arg(z1), z2 != 0
		denied = !readablePragmas[name] ||
			setting && (name == "foreign_keys" || name == "page_size" || name == "encoding" || name == "schema_version")
	case sqlite.SQLITE_CREATE_VTABLE, sqlite.SQLITE_DROP_VTABLE:
		module := arg(z2)
		denied = module != "fts5" && module != "rtree"
	case sqlite.SQLITE_FUNCTION:
		denied = arg(z2) == "load_extension"
	}
	if denied {
		return sqlite.SQLITE_DENY
	}
	return sqlite.SQLITE_OK
}

func (d *db) guard(on bool) {
	fn := uintptr(0)
	if on {
		fn = funcPointer(authorize)
	}
	sqlite.Xsqlite3_set_authorizer(d.tls, d.h, fn, 0)
}

// Run executes statements as one transaction. It returns the new image, or the
// same one if nothing changed. After an error the image passed in still holds.
func Run(ctx context.Context, image []byte, statements []Statement, maxBytes int) ([]Result, []byte, error) {
	if !configured {
		return nil, nil, errors.New("SQLite was started without a memory limit")
	}
	if len(image) > maxBytes {
		return nil, nil, errors.New("the database is over its size limit")
	}
	d, err := open(image, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	defer d.close()

	stop := libc.Xcalloc(d.tls, 1, types.Size_t(4))
	fired := make(chan struct{})
	cancel := context.AfterFunc(ctx, func() { atomic.StoreInt32((*int32)(ptr(stop)), 1); close(fired) })
	defer func() {
		if !cancel() {
			<-fired
		}
		libc.Xfree(d.tls, stop)
	}()
	sqlite.Xsqlite3_progress_handler(d.tls, d.h, 1000, funcPointer(progress), stop)

	if _, err := d.script(Statement{SQL: "BEGIN"}); err != nil {
		return nil, nil, err
	}
	d.guard(true)
	results := []Result{}
	for _, s := range statements {
		r, err := d.script(s)
		if err != nil {
			return nil, nil, err
		}
		results = append(results, r...)
	}
	d.guard(false)
	changed := d.changed
	if _, err := d.script(Statement{SQL: "COMMIT"}); err != nil {
		return nil, nil, err
	}
	if !changed {
		return results, image, nil
	}
	size := d.slot
	p := sqlite.Xsqlite3_serialize(d.tls, d.h, sqlite.Xsqlite3_db_name(d.tls, d.h, 0), size, 0)
	if p == 0 {
		return nil, nil, errors.New("could not read the database back")
	}
	defer sqlite.Xsqlite3_free(d.tls, p)
	out := unsafe.Slice((*byte)(ptr(p)), *(*int64)(ptr(size)))
	if len(out) > maxBytes {
		return nil, nil, errors.New("the database has reached its size limit")
	}
	// A write that ends where it started still updates the counters in the file header.
	if n := len(out); n == len(image) && n > 100 && bytes.Equal(out[:24], image[:24]) && bytes.Equal(out[28:92], image[28:92]) && bytes.Equal(out[100:], image[100:]) {
		return results, image, nil
	}
	return results, bytes.Clone(out), nil
}

// script runs every statement in a text.
func (d *db) script(s Statement) (results []Result, err error) {
	if strings.IndexByte(s.SQL, 0) >= 0 {
		return nil, errors.New("the SQL contains a NUL character")
	}
	text, err := libc.CString(s.SQL)
	if err != nil {
		return nil, err
	}
	defer libc.Xfree(d.tls, text)
	defer d.unbind()
	used := 0
	for rest := text; *(*byte)(ptr(rest)) != 0; {
		rc := sqlite.Xsqlite3_prepare_v2(d.tls, d.h, rest, -1, d.slot, d.slot+8)
		if rc != sqlite.SQLITE_OK {
			return nil, d.err()
		}
		stmt := *(*uintptr)(ptr(d.slot))
		rest = *(*uintptr)(ptr(d.slot + 8))
		if stmt == 0 { // a comment or blank text
			continue
		}
		r, n, err := d.run(stmt, s.Params)
		sqlite.Xsqlite3_finalize(d.tls, stmt)
		if err != nil {
			return nil, err
		}
		used = max(used, n)
		results = append(results, r)
	}
	if used < len(s.Params) {
		return nil, fmt.Errorf("%d parameters given, but the SQL uses %d", len(s.Params), used)
	}
	return results, nil
}

func (d *db) run(stmt uintptr, params []any) (r Result, used int, err error) {
	used = int(sqlite.Xsqlite3_bind_parameter_count(d.tls, stmt))
	if used > len(params) {
		return r, 0, fmt.Errorf("the SQL uses %d parameters, but %d were given", used, len(params))
	}
	for i, v := range params[:used] {
		if err := d.bind(stmt, int32(i+1), v); err != nil {
			return r, 0, err
		}
	}
	reads := sqlite.Xsqlite3_stmt_readonly(d.tls, stmt) != 0
	before := sqlite.Xsqlite3_total_changes(d.tls, d.h)
	columns := int(sqlite.Xsqlite3_column_count(d.tls, stmt))
	r.Columns, r.Rows = make([]string, columns), [][]any{}
	for i := range columns {
		r.Columns[i] = libc.GoString(sqlite.Xsqlite3_column_name(d.tls, stmt, int32(i)))
	}
	for {
		switch rc := sqlite.Xsqlite3_step(d.tls, stmt); rc {
		case sqlite.SQLITE_DONE:
			if !reads {
				d.changed = true
				if sqlite.Xsqlite3_total_changes(d.tls, d.h) != before {
					r.Changes = int64(sqlite.Xsqlite3_changes(d.tls, d.h))
					r.LastID = int64(sqlite.Xsqlite3_last_insert_rowid(d.tls, d.h))
				}
			}
			return r, used, nil
		case sqlite.SQLITE_ROW:
			if len(r.Rows) >= maxRows || d.budget <= 0 {
				r.Truncated = true
				if reads {
					return r, used, nil
				}
				continue // a write must run to its end
			}
			row := make([]any, columns)
			for i := range row {
				row[i] = d.column(stmt, int32(i))
			}
			r.Rows = append(r.Rows, row)
		default:
			return r, 0, d.err()
		}
	}
}

func (d *db) bind(stmt uintptr, i int32, value any) error {
	hold := func(b []byte) uintptr {
		p := libc.Xmalloc(d.tls, types.Size_t(len(b)+1))
		copy(unsafe.Slice((*byte)(ptr(p)), len(b)), b)
		d.bound = append(d.bound, p)
		return p
	}
	rc := int32(sqlite.SQLITE_MISUSE)
	switch v := value.(type) {
	case nil:
		rc = sqlite.Xsqlite3_bind_null(d.tls, stmt, i)
	case int64:
		rc = sqlite.Xsqlite3_bind_int64(d.tls, stmt, i, v)
	case float64:
		rc = sqlite.Xsqlite3_bind_double(d.tls, stmt, i, v)
	case string:
		rc = sqlite.Xsqlite3_bind_text(d.tls, stmt, i, hold([]byte(v)), int32(len(v)), 0)
	case []byte:
		rc = sqlite.Xsqlite3_bind_blob(d.tls, stmt, i, hold(v), int32(len(v)), 0)
	}
	if rc != sqlite.SQLITE_OK {
		return fmt.Errorf("parameter %d: %w", i, d.err())
	}
	return nil
}

// column returns nil, int64, float64, string or []byte.
func (d *db) column(stmt uintptr, i int32) any {
	d.budget -= 8
	switch sqlite.Xsqlite3_column_type(d.tls, stmt, i) {
	case sqlite.SQLITE_INTEGER:
		return int64(sqlite.Xsqlite3_column_int64(d.tls, stmt, i))
	case sqlite.SQLITE_FLOAT:
		f := sqlite.Xsqlite3_column_double(d.tls, stmt, i)
		if math.IsInf(f, 0) {
			return fmt.Sprint(f) // JSON has no infinity
		}
		return f
	case sqlite.SQLITE_TEXT, sqlite.SQLITE_BLOB:
		text := sqlite.Xsqlite3_column_type(d.tls, stmt, i) == sqlite.SQLITE_TEXT
		p := sqlite.Xsqlite3_column_blob(d.tls, stmt, i)
		n := int(sqlite.Xsqlite3_column_bytes(d.tls, stmt, i))
		d.budget -= n
		b := []byte{}
		if p != 0 && n > 0 {
			b = bytes.Clone(unsafe.Slice((*byte)(ptr(p)), n))
		}
		if text && utf8.Valid(b) {
			return string(b)
		}
		return b
	}
	return nil
}
