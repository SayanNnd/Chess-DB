# For agents and contributors

Read [docs/plan.md](docs/plan.md) first. It holds the scope, the storage format, the status of each stage, the limits and the decisions. Write new requests there before the code, and update the status when a stage is done.

## Commands

```text
go build ./cmd/chessdb        build
go run ./cmd/chessdb serve    run on http://127.0.0.1:8347, data in ./data
go vet ./... && go test ./... check
go test -race ./internal/...    needs a C compiler
go test ./internal/server -bench . -run xx
MEASURE=1 go test ./internal/server -run Measure -v          the numbers in the README
go test ./internal/server -run TestPostgresHostedIndex -v   set CHESSDB_TEST_POSTGRES to a disposable loopback PostgreSQL URL
```

For a trial run, use another folder and port: `serve -data SOME_TEMP_DIR -addr 127.0.0.1:8348`.

## Layout

- `codec`: bytes to chess games and back, with its own move generator
- `internal/memdb`: runs SQL on a SQLite database that is only bytes in memory
- `internal/server`: Lichess client, storages, HTTP API, and the pages in `web`
- `cmd/chessdb`: command line
- `sdk`, `examples`: clients
- `render.yaml`, `vercel.json`, `deploy`, `docs/hosting.md`: deployment and configuration
- `internal/server/postgres.go` and `index_backup.go`: hosted PostgreSQL index and portable backup and restore

In `internal/server`: `log.go` commits, blocks and replay; `sql.go`, `files.go`, `queue.go` (big files), `storage.go`, `apikey.go` (programs, storages loaded for them), `account.go` (sign-in, sessions), `store.go` (index, limits, operator), `views.go` (dashboard numbers), `server.go` (routes), `staging.go` (folder or S3), `upgrade.go`.

In `web`: `dom.js` shared parts, `core.js` state and dialogs, `app.js` frame and routes, `landing.js`, `account.js` and `storage.js` pages, `board.js`, `code.js` (colours, SQL editor), `docs.html` and `docs.js`. After a change of a route, error code or limit, update `docs.html`: `docs_test.go` compares them and runs its examples. The first `data-setup` example comes before all others of its language.

## Rules

- Tests never contact the real Lichess. Use the fake server in `internal/server/fake_test.go`.
- One request to Lichess at a time. Respect its limits; never use several accounts to get around them.
- No keys, tokens or personal data in logs, commits, test data or documentation.
- Never read, change or delete the user's `data` folder. Work on a temporary one.
- Storage keys stay in memory. The only copy on disk is sealed with the API key (`apikey.go`). Do not write them anywhere else.
- Changes to the storage format must keep reading what earlier versions wrote.
- No new dependencies without a strong reason. The web page has no build step.
- Do not add AI tools as commit authors or co-authors.
