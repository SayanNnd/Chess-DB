# Chess-DB

A self-hosted key-value store that saves every value as legal chess games. You send bytes over HTTP, and the server stores the games in private studies on your own Lichess account, or as PGN files on your disk. Replaying the moves gives back the exact bytes.

It is a toy experiment for one person on their own computer, not a serious database. **Values are not encrypted**: anyone with the moves can recover the value. Store only non-sensitive data and keep your original files.

## Status

Working: the encoder and decoder, a command line tool, the HTTP server, the web UI, and Go, JavaScript and Python clients. The automated tests use a fake Lichess server, never the real site.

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
go run ./cmd/chessdb serve
```

Open <http://127.0.0.1:8347> in a browser. There is no login. You can store, open, replace and delete values, and replay each game to see which bits every move carries.

Data goes to `./data`; choose another place with `-data DIR`. If another app's page appears at that address, your browser cached it for that port; start the server with a different one, such as `-addr 127.0.0.1:8348`.

`chessdb` below means `go run ./cmd/chessdb`, or the binary from `go build ./cmd/chessdb`.

Because there is no login, the server accepts only connections from this computer and refuses requests that other websites make through your browser. Any program or person using this computer can still read and change your values.

A data directory from an earlier version, with projects and tokens, is upgraded the first time it is opened. Stop the old server first. The earlier index is saved next to the new one as `index-before-upgrade-*.db`. If two projects used the same key, the first keeps it and the other becomes `project:key`.

`chessdb backup NEW_DIR` copies the index and the games. It leaves out the Lichess login and does not download values stored there. To restore, pass that directory to `-data`. Games alone cannot recover keys.

## Lichess storage

In the web UI, choose **Connect Lichess**, open the link, and approve access on Lichess. New values then go to your account; without a connection they stay on disk. Each write can also choose: **Store in** in the UI, or `?store=lichess` and `?store=local` in the API.

- A value becomes the chapters of one private study named "Chess-DB data". The local index remembers which study and chapters belong to each key, so keep the data directory.
- Reading downloads the study, replays the games, and checks the result. A replacement is uploaded and read back before the old value is removed, so a failed write keeps the old value.
- The app asks only for the `study:read` and `study:write` permissions, and never for your password. The access token stays on the server: encrypted for your Windows account, or in an owner-only file on other systems. **Disconnect Lichess** revokes it.
- It touches only studies it created, and in them only its own chapters. Lichess has no API to delete a study, so deleting a value leaves an empty study, which the next write reuses. You can delete it on Lichess.
- Limits: 4 KiB per value (about 44 games; very repetitive data may need more than the 60 games allowed and is refused). [Lichess allows](https://github.com/lichess-org/lila/blob/master/modules/web/src/main/Limiters.scala) about 30 new studies and 1,000 imported chapters per day. Requests go one at a time, and after a rate limit reply the app waits a full minute.

Lichess has not approved this use. The copy of its terms we could read, [published on Steam in 2023](https://store.steampowered.com//eula/2373460_eula_0), neither allows nor forbids storing data in studies, and lets Lichess limit or close accounts. Keep it small, and expect that it may stop working.

## Command line

```text
chessdb encode sample.bin games.pgn
chessdb decode games.pgn recovered.bin
chessdb check games.pgn
```

`encode` and `decode` never overwrite an existing file, and `decode` writes only after the checksum passes. `check` reads a PGN from any source, confirms that it parses, and says whether it holds a Chess-DB value. It stores nothing.

## HTTP API

No login is needed. Requests must use `localhost`, `127.0.0.1` or `[::1]` as the host, and browsers may call the API only from its own page. Keys match `[A-Za-z0-9._:-]{1,128}`, except `.` and `..`. Values are at most 64 KiB on disk and 4 KiB on Lichess.

| Request | Result |
| --- | --- |
| `PUT /v1/keys/{key}` | Stores the raw body and its `Content-Type`. `201` when created, `204` when replaced. `?store=lichess` or `?store=local` picks the place; the default is Lichess when connected. |
| `GET /v1/keys/{key}` | Returns the bytes and content type. `404` if unknown. |
| `DELETE /v1/keys/{key}` | `204`, also if unknown. Local PGN files stay on disk; Lichess chapters are deleted. |
| `GET /v1/keys` | `{"keys":[{"key","contentType","size","games","store","url"}]}`; `url` is the Lichess study |
| `GET /v1/keys/{key}/games/{n}` | Game `n`, from 1: `{"key","game","games","bitOffset","result","pgn","moves":[{"uci","san","legal","bits"}]}` |
| `GET /v1/lichess` | `{"connected","user","maxBytes"}` |
| `POST /v1/lichess` | Starts a login: `{"url"}`. Open it in the same browser. |
| `DELETE /v1/lichess` | Revokes the Lichess token and forgets it. |

Errors are `{"error":"message"}`: `400` malformed key, `403` another host name or website, `409` Lichess account not connected, `413` value too large, `500` a stored game is missing or corrupt, `502` Lichess failed or refused, `503` Lichess rate limit. Partial data is never returned.

## Clients

Clients without chess dependencies are in [sdk](sdk) (Go, JavaScript, Python). Examples that store JSON under `user:123`:

```text
go run ./examples/go
node examples/js/main.mjs
```

## Tests

```text
go vet ./...
go test ./...
go test ./codec -run xx -fuzz FuzzRoundTrip -fuzztime 30s
```

They cover round trips, damaged PGN files, restarts, interrupted and concurrent writes, requests from other websites, upgrades, backups, and Lichess storage against a fake Lichess server (login, partial imports, failed replacements, rate limits, revoked access, altered games). The web UI and the clients have no automated tests in this repository.

## Limits

- Speed is bound by legal move generation. A 64 KiB value took about 13 seconds to write and 4 to read on one laptop; small values take milliseconds.
- Replaced and deleted local values leave their PGN files in `data/games`, so the directory only grows.
- There is no create-only write. The last write wins.

## Why not Chess.com

Its [public API](https://www.chess.com/news/view/published-data-api) is read-only, and its [rules](https://www.chess.com/legal/fair-play) require every move to be your own. This project does not write there.

Not affiliated with Lichess or Chess.com.
