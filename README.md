# Chess_DB

A self-hosted key-value store that saves every value as legal chess games. You send bytes over HTTP, and the server writes them as PGN files on your disk. Replaying the moves gives back the exact bytes.

It is an experiment, not a serious database. Games are not private: anyone with the moves can recover the value. Store only non-sensitive data and keep your original files.

## Status

Working: the encoder and decoder, a command line tool, the HTTP server, the web UI, and Go, JavaScript and Python clients.

**Storage is local only. Nothing is saved to Chess.com or any other chess site**, and there is no account linking. See [Goal: linked accounts](#goal-linked-accounts).

## How the encoding works

1. The value gets a 16-byte header: `CDB1`, its length, and a CRC32 checksum.
2. Before each half-move, all N legal moves are sorted by their UCI text, such as `b1c3`.
3. The next k bits of the value pick one of the first 2^k moves, where 2^k is the largest power of two that fits in N.
4. When a game ends, or reaches 200 half-moves, a new game starts with the next bit.

The opening position has 20 legal moves, so the first move carries 4 bits: `0011` is move 3, `b1c3`. Decoding replays the games and reads each move's place in the sorted list. Damaged, missing, reordered or extra games are rejected.

The full design is in [docs/plan.md](docs/plan.md).

## Quick start

Needs Go 1.27.5 or later.

```text
git clone https://github.com/SayanNnd/Chess-DB
cd Chess-DB
go run ./cmd/chessdb token issue demo
go run ./cmd/chessdb serve
```

Open <http://127.0.0.1:8080> and connect with the token that the first command printed. In the web UI you can store, open, replace and delete values, and replay each game to see which bits every move carries.

Data goes to `./data`; choose another place with `-data DIR`.

`chessdb` below means `go run ./cmd/chessdb`, or the binary from `go build ./cmd/chessdb`.

`chessdb token issue` on an existing project replaces its token. `chessdb token revoke demo` disables it and keeps the data. Both work while the server runs.

Outside localhost the server requires HTTPS: `chessdb serve -addr 0.0.0.0:8443 -tls-cert cert.pem -tls-key key.pem`.

`chessdb backup NEW_DIR` copies the index and the games. To restore, pass that directory to `-data`. Games alone cannot recover project names or keys.

## Command line

```text
chessdb encode sample.bin games.pgn
chessdb decode games.pgn recovered.bin
chessdb check games.pgn
```

`encode` and `decode` never overwrite an existing file, and `decode` writes only after the checksum passes. `check` reads a PGN from any source, confirms that it parses, and says whether it holds a Chess_DB value. It stores nothing.

## HTTP API

Send `Authorization: Bearer TOKEN` with every request. The token selects the project. Keys match `[A-Za-z0-9._:-]{1,128}`, except `.` and `..`. Values are at most 64 KiB.

| Request | Result |
| --- | --- |
| `PUT /v1/keys/{key}` | Stores the raw body and its `Content-Type`. `201` when created, `204` when replaced. |
| `GET /v1/keys/{key}` | Returns the bytes and content type. `404` if unknown. |
| `DELETE /v1/keys/{key}` | `204`, also if unknown. The PGN files stay on disk. |
| `GET /v1/keys` | `{"keys":[{"key","contentType","size","games"}]}` |
| `GET /v1/keys/{key}/games/{n}` | Game `n`, from 1: `{"key","game","games","bitOffset","result","pgn","moves":[{"uci","san","legal","bits"}]}` |

Errors are `{"error":"message"}`: `400` malformed key, `401` missing, invalid or revoked token, `413` value too large, `500` a stored game is missing or corrupt. Partial data is never returned.

## Clients

Clients without chess dependencies are in [sdk](sdk) (Go, JavaScript, Python). Examples that store JSON under `user:123`:

```text
CHESSDB_TOKEN=... go run ./examples/go
CHESSDB_TOKEN=... node examples/js/main.mjs
```

## Tests

```text
go vet ./...
go test ./...
go test ./codec -run xx -fuzz FuzzRoundTrip -fuzztime 30s
```

They cover round trips, damaged PGN files, restarts, interrupted and concurrent writes, tokens, and backups. The web UI and the clients have no automated tests in this repository.

## Limits

- Speed is bound by legal move generation. A 64 KiB value took about 13 seconds to write and 4 to read on one laptop; small values take milliseconds.
- Replaced and deleted values leave their PGN files in `data/games`, so the directory only grows.
- There is no create-only write. The last write wins.

## Goal: linked accounts

The intended direction is a hosted site where people connect their own chess account and manage their data there. None of it exists yet.

The constraint is policy. As checked on 30 December 2026, Chess.com's [Fair Play Policy](https://www.chess.com/legal/fair-play) requires every move to be your own and bans manipulated games, its [User Agreement](https://www.chess.com/legal/user-agreement) bans bots, and its [public API](https://www.chess.com/news/view/published-data-api) is read-only. This project will not write games to a chess site without that site's permission, and will never ask for a chess account password or session cookie.

Not affiliated with Chess.com.
