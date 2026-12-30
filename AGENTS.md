# For agents and contributors

Read [docs/plan.md](docs/plan.md) first. It holds the scope, the storage format, the status of each stage, the limits and the decisions. Write new requests there before the code, and update the status when a stage is done.

## Commands

```text
go build ./cmd/chessdb        build
go run ./cmd/chessdb serve    run on http://127.0.0.1:8347, data in ./data
go vet ./... && go test ./... check
go test -race ./internal/...    needs a C compiler
go test ./internal/server -bench . -run xx
UPDATE_SAMPLE=1 go test ./internal/server -run SampleGame    after a change of the format or the game view
MEASURE=1 go test ./internal/server -run Measure -v          the numbers in the README
```

For a trial run, use another folder and port: `serve -data SOME_TEMP_DIR -addr 127.0.0.1:8348`.

## Layout

- `codec`: bytes to chess games and back, with its own move generator
- `internal/memdb`: runs SQL on a SQLite database that is only bytes in memory
- `internal/server`: Lichess client, storages, HTTP API, and the web page in `web`
- `cmd/chessdb`: command line
- `sdk`, `examples`: clients
- `deploy`, `docs/hosting.md`: for a hosted server

In `internal/server`: `log.go` commits, blocks and replay; `sql.go`, `files.go`, `queue.go` (big files), `storage.go`, `account.go` (sign-in, sessions), `store.go` (index, limits, operator), `views.go` (dashboard numbers), `server.go` (routes), `staging.go` (folder or S3), `upgrade.go`.

## Rules

- Tests never contact the real Lichess. Use the fake server in `internal/server/fake_test.go`.
- One request to Lichess at a time. Respect its limits; never use several accounts to get around them.
- No keys, tokens or personal data in logs, commits, test data or documentation.
- Never read, change or delete the user's `data` folder. Work on a temporary one.
- Storage keys stay in memory. Do not write them anywhere.
- Changes to the storage format must keep reading what earlier versions wrote.
- No new dependencies without a strong reason. The web page has no build step.
- Do not add AI tools as commit authors or co-authors.
