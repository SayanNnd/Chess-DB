# Chess-DB

SQL databases and file storage, kept as legal chess games on Lichess.

You make a storage, and get a SQL database, a place for files, and an API key for your programs. Chess-DB compresses and encrypts everything, turns the bytes into chess moves, and saves the games in private studies on your own Lichess account. Replaying the moves gives back the exact bytes.

![The first page turns what you type into a chess game](docs/images/landing.png)

It is a toy experiment, not a serious database. Keep your original files, and please keep it small: Lichess is free and runs on donations.

## Start

Needs [Go](https://go.dev/dl/) 1.27.5 or later, and a Lichess account.

```text
git clone https://github.com/SayanNnd/Chess-DB
cd Chess-DB
go build ./cmd/chessdb
```

On Windows, double-click `chessdb.exe`. Your browser opens the dashboard. Elsewhere, or to choose the folder and port:

```text
./chessdb serve -data ./data -addr 127.0.0.1:8347
```

Then:

1. Press **Connect Lichess** and allow access to studies. Chess-DB asks for nothing else.
2. Press **New storage** and save the key it shows. **It is shown once, and nobody can recover it.**
3. Use the SQL editor, upload files, or look at the games.

Closing the window stops the server. After a restart the dashboard asks for the storage key again. Programs with an API key just go on.

This mode is for you alone: it accepts connections only from your own computer and has no sign-in, so any program you run can reach storages that are open in the dashboard.

## What it does

![The overview, with games sent, space, storages and activity](docs/images/overview.png)

- **SQL**: any SQLite statement, with parameters, tables and schema in the dashboard, and export as a normal SQLite file. One request is one transaction.
- **Files** up to 1 MiB, in folders. Click a supported image or video filename to preview it in your browser. The knight beside a stored file opens its encrypted data blocks.
- **Tables** → **View moves** opens SQL history, starting at the latest SQL note mentioning the selected table when available. Notes can be truncated. Each game represents part of a database change that can span multiple tables.
- **Games**: step through every game and see which bits each move carries.
- **History**: look at the database as it was after any change, and restore it. Nothing is erased.
- **Recovery**: the Lichess account and the storage key are enough to get everything back on another computer.
- **Account and settings**: games sent today, space and sessions; theme, board, editor, automatic locking and a lower daily budget for big files.

![The SQL editor with a query and its result](docs/images/sql.png)

## Use it from a program

![The API documentation, with examples in four languages](docs/images/docs.png)

Create an API key on the storage's Connect page. **The API works at any time**: nobody has to open the storage first, also after a restart.

```js
import { Client } from './sdk/js/chessdb.mjs';

const db = new Client('http://127.0.0.1:8347', process.env.CHESSDB_API_KEY);
await db.sql('INSERT INTO notes (text) VALUES (?)', ['Hello']);
await db.put('notes/hello.txt', 'Hello', 'text/plain');
```

```bash
curl http://127.0.0.1:8347/api/v1/sql -H "Authorization: Bearer $CHESSDB_API_KEY" \
  -d '{"sql": "SELECT * FROM notes WHERE id = ?", "params": [1]}'
```

The full documentation is at `/docs` on every running server, such as <http://127.0.0.1:8347/docs>, and needs no sign-in. It has every endpoint, error code and limit, with examples in curl, JavaScript, Python and Go. The [clients](sdk) for JavaScript, Python and Go are one file each.

**An API key gives full access to the data of its storage.** Keep it as safe as the storage key, and out of browser code, URLs and repositories.

### Hosted API Bench results

Initial production runs through API Bench to `https://chess-storage.vercel.app`. These are observations from one client and one session. They include network and hosting time, so they are not comparable with the local server measurements below in [docs/plan.md](docs/plan.md).

| Test | Requests and load | Duration | Average | p95 | Throughput | Result |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| SQL read | POST `/api/v1/sql`, fixed concurrency 1, 30 requests | 4.69 s | 156.44 ms | 310.08 ms | 6.39 req/s | 30/30 HTTP 200 |
| SQL write | POST `/api/v1/sql`, fixed concurrency 1, 30 requests | 66.21 s | 2,207.18 ms | 2,791.28 ms | 0.45 req/s | 29 HTTP 200, 1 timeout |
| SQL ramp-up | POST `/api/v1/sql`, up to 10 in flight, 40 requests | 3.00 s | 190.44 ms | 334.93 ms | 13.30 req/s | 40/40 HTTP 200 |
| SWARM | GET `/api/v1/tables`, 6 virtual users, 1,000 ms pause, 10 requests | 1.95 s | 469.63 ms | 766.15 ms | 5.12 req/s | 10/10 HTTP 200 |

All read, ramp-up and SWARM requests returned HTTP 200. The write run completed 29 of 30 requests and had one timeout. Its SQL body isn't visible in the screenshot. The write average is about 14 times the read average, with one timeout among the 30 attempts. Ramp-up allowed up to 10 requests in flight and reached about 2.1 times the single-flight read throughput. SWARM spread 10 GET requests across 6 virtual users and had a 766.15 ms p95. The screenshot crop doesn't show the SWARM URL, so the endpoint shown here follows the setup from the preceding SWARM attempt. These are observations from different request mixes, not a controlled comparison of identical workloads.

Examples to run: `go run ./examples/go` and `node examples/js/main.mjs`, with `CHESSDB_API_KEY` set.

## How bytes become moves

Before every move, all legal moves are sorted by name. If there are 20, the next 4 bits of the data pick one of the first 16. So `0011` as the first move is number 3, `b1c3`. Reading the game back gives the position of each move in the list, and so the bits. One game carries about 97 bytes.

![A game of a storage, with the bits that the current move carries](docs/images/games.png)

A change to a storage becomes a commit: the changed database pages or the file's details, compressed, encrypted with AES-256-GCM, and cut into blocks of at most 63 games. Every commit names the one before. A write counts as done only after its games were read back from Lichess and compared.

The exact format is in [docs/plan.md](docs/plan.md).

## Big files, slowly

A 1 MiB file of incompressible data takes about 11,000 games. Chess-DB can send it across multiple days.

- The file is compressed, encrypted and cut into blocks once. The encrypted blocks wait on disk in local mode or in a private Neon Object Storage bucket on Render.
- Large uploads add load to Lichess and can use the entire account budget. Confirm once before sending a batch. Lower the budget in Settings to reserve games for other writes. The worker takes turns across accounts.
- It needs neither the key nor the user. A restart continues where it stopped. After a crash it looks on Lichess for the last block before sending it again, so none is missing or doubled.
- At the end it reads every block a second time and compares checksums, and only then adds the file.

| Random bytes, which do not compress | Games | Days | Requests |
| --- | --- | --- | --- |
| 10 KB | 108 | at once | 8 |
| 100 KB | 1,033 | 2 | 78 |
| 1 MiB | 10,855 | 12 | 782 |

Text compresses well: this project's 7.6 KB earlier README took 36 games instead of 77.

This shows an idea and is not for moving files around. Please do not use it for more than that.

## Limits

Each account gets 1,000 games per rolling 24 hours, shared by large uploads and other writes. The defaults allow 1 MiB per file, 5 MiB total, 5 storages with 3 open, one big file at a time, 2 MiB per database and 60 API requests a minute. The server has no shared daily cap by default. It sends one Lichess request at a time and pauses for a minute after a "too many requests" reply.

Deleting a file frees its space. Deleting rows does not, because the history is kept.

Using several accounts to get around the limits is not tolerated. Lichess has not approved this project, and may limit or close accounts. Use it with that in mind.

## What the encryption protects

- **Lichess**, and anyone who sees your studies, can tell that Chess-DB made them, how many games there are and when they came. They cannot read names or contents, or change something unnoticed.
- **The internal index** holds account and storage metadata, usage, and pending jobs. It uses SQLite locally and Neon PostgreSQL on Render. API keys are checked against stored hashes. Each API key can decrypt its own sealed copy of the storage key. Hosted Lichess tokens are encrypted with the server secret. Local mode uses Windows account protection or filesystem permissions on other platforms.
- **Not protected**: a storage in use on a computer that someone else controls. The person who runs a server could read your storages from its memory while they are open or a program uses them.

## Command line

```text
chessdb encode sample.bin games.pgn     turn a file into games, without Lichess or encryption
chessdb decode games.pgn recovered.bin
chessdb check games.pgn                 check any PGN file
chessdb backup NEW_DIR                  copy the index, without the Lichess login
chessdb restore-index BACKUP_DIR        import a backup into an empty PostgreSQL index
```

Use a storage on one server at a time.

## Coming from an earlier version

Stop the old server, build again and start it with the same folder. The index is upgraded, and the old one is kept next to it as `index-before-upgrade-*.db`. Connect Lichess again if asked. Replace API keys from before, or use each once while its storage is open.

Values of the first versions are no longer shown. Nothing of them was deleted. To remove them yourself, stop the server first, then:

- Delete `data/games` and `data/index-before-upgrade-*.db`. `chessdb decode` still reads the PGN files before that.
- On lichess.org, open your studies and delete the ones named `Chess-DB data`. Keep `Chess-DB log` and `Chess-DB files`: your storages live there.

## Hosting

[docs/hosting.md](docs/hosting.md) explains how to host it on Vercel, Render and Neon with open Lichess sign-in. The internal index and encrypted staging survive Render restarts. Queued uploads pause while the free service sleeps. Ask Lichess first using the draft in the guide.

## Development

```text
go vet ./...
go test ./...
go test -race ./internal/...            needs a C compiler
go test ./internal/server -bench . -run xx
```

The tests use a fake Lichess and never the real site. [AGENTS.md](AGENTS.md) describes the layout and rules, and [docs/plan.md](docs/plan.md) is the plan.

## Why not Chess.com

Its [public API](https://www.chess.com/news/view/published-data-api) is read-only, and its [rules](https://www.chess.com/legal/fair-play) require every move to be your own.

Not affiliated with Lichess or Chess.com.

## License

The [Chess-DB Source License](LICENSE) allows use, modification and redistribution, including commercial use and reuse in compatible open-source projects. Keep the license and copyright notice with distributed copies. The restrictions below make Chess-DB source-available.

Do not use Chess-DB code or documentation to train or fine-tune AI models or build training datasets. Do not overload or disrupt Lichess or evade its limits. Follow the [Lichess terms](https://lichess.org/terms-of-service) and [API rules](https://lichess.org/api), including one request at a time and a pause of at least one minute after HTTP 429.

The [chess pieces](#chess-piece-credits), [Figtree](internal/server/web/fonts/figtree-LICENSE.txt) and [IBM Plex Mono](internal/server/web/fonts/plex-mono-LICENSE.txt) retain their own licenses.

## Chess piece credits

[Colin M. L. Burnett](https://commons.wikimedia.org/wiki/User:Cburnett) created the [Cburnett pieces distributed by Lichess](https://github.com/lichess-org/lila/tree/master/public/piece/cburnett). Chess-DB combines the 12 SVGs into one [editable sprite](internal/server/web/pieces.svg). The artwork and sprite are licensed under [GPL v2 or later](docs/GPL-2.0.txt), as listed in [Lichess’s credits](https://github.com/lichess-org/lila/blob/master/COPYING.md).

Source files for White and Black

| Piece | White | Black |
| --- | --- | --- |
| King | [Chess_klt45.svg](https://commons.wikimedia.org/wiki/File:Chess_klt45.svg) | [Chess_kdt45.svg](https://commons.wikimedia.org/wiki/File:Chess_kdt45.svg) |
| Queen | [Chess_qlt45.svg](https://commons.wikimedia.org/wiki/File:Chess_qlt45.svg) | [Chess_qdt45.svg](https://commons.wikimedia.org/wiki/File:Chess_qdt45.svg) |
| Rook | [Chess_rlt45.svg](https://commons.wikimedia.org/wiki/File:Chess_rlt45.svg) | [Chess_rdt45.svg](https://commons.wikimedia.org/wiki/File:Chess_rdt45.svg) |
| Bishop | [Chess_blt45.svg](https://commons.wikimedia.org/wiki/File:Chess_blt45.svg) | [Chess_bdt45.svg](https://commons.wikimedia.org/wiki/File:Chess_bdt45.svg) |
| Knight | [Chess_nlt45.svg](https://commons.wikimedia.org/wiki/File:Chess_nlt45.svg) | [Chess_ndt45.svg](https://commons.wikimedia.org/wiki/File:Chess_ndt45.svg) |
| Pawn | [Chess_plt45.svg](https://commons.wikimedia.org/wiki/File:Chess_plt45.svg) | [Chess_pdt45.svg](https://commons.wikimedia.org/wiki/File:Chess_pdt45.svg) |
