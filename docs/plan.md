# Chess-DB plan

The single source for what this project is, how it stores data, what is done and what comes next. Anyone picking up the work, person or agent, starts here. New requests are written down here before the code.

## Goal

A small experiment that offers storages, each with a SQL database and a file bucket, and keeps everything as encrypted chess games in private studies on each user's own Lichess account. The Lichess account and the storage key are enough to get everything back anywhere.

One Go binary with two modes:

- **Local**: on your own computer, reachable from this computer only, no sign-in. The default, and for development.
- **Hosted**: a public HTTPS server that runs all day for a few invited users, who sign in with Lichess.

## Status

| Stage | What | Status |
| --- | --- | --- |
| 1 | Codec: moves carry bytes, compression, encryption | in progress |
| 2 | Storages: create, open, lock, delete, recover | next |
| 3 | SQL database per storage | next |
| 4 | Files per storage | next |
| 5 | API keys, HTTP API, clients | next |
| 6 | Dashboard | next |
| 7 | Hosted mode | next |
| 8 | Big files: staged, then sent over several days | next |
| 9 | Time travel for the database | next |
| 10 | NoSQL documents | later |

## Architecture

```text
browser dashboard ----\
                       >-- HTTP server -- open storages in memory -- log of commits -- blocks -- games -- Lichess studies
programs with API key -/        |                                                                  ^
                                +-- index.db: names, study IDs, hashes, sessions, usage            |
                                +-- staging: encrypted blocks of big files (folder or S3) -- daily worker
```

- `codec`: bytes to games and back. Knows nothing about Lichess.
- `internal/server`: the Lichess client, accounts, storages, SQL, files, HTTP and the web page.
- `cmd/chessdb`: starts the server, plus offline encode, decode and check.
- `sdk`: small clients for the API.

A storage key is never in the index, the staging area or a log line.

## Storage format

**Moves.** Each game starts from the standard position. Before every half-move, sort all N legal moves by lowercase UCI text. With the largest k such that 2^k <= N, the next k bits, most significant first, pick the move at that index. A game that ends, or reaches 200 half-moves, is followed by a new one. Zeros pad the last move only. A game carries about 97 bytes.

**Stream.** A 16-byte header, then the content: 4 bytes format, 8 bytes content length, 4 bytes CRC32. Numbers are big-endian.

| Format | Content | CRC32 of |
| --- | --- | --- |
| `CDB1` | the bytes as they are | the bytes |
| `CDB2` | DEFLATE, used only when smaller | the original bytes |
| `CDB3` | 12-byte nonce and AES-256-GCM box | the box |

Storages use `CDB3`. The first two are for offline files and old values, and stay readable.

**Block.** One `CDB3` stream of at most 63 games, all in one study. All its games carry `[Event "Chess-DB <block ID>"]`, an ID made of a fingerprint of the storage and random or hashed digits. It says nothing about the content. It groups the games again and lets the app delete exactly what it uploaded. Inside the box, the first byte says what the block is:

- log block: `1`, 4 random bytes naming the commit, its sequence number, part number, number of parts, data
- file block: `2`, data

**Commit.** The data of its log blocks, joined and expanded: kind, sequence number, time, 8 bytes of the previous commit's SHA-256, then the change:

- `c` storage created: its name
- `s` SQL: 8 bytes of the new database image's SHA-256, the commit it restores or 0, the first characters of the SQL text, then each changed 1 KiB page as an XOR with the page before
- `f` file stored: name, type, size, SHA-256, file ID, and the study of each part. Block IDs come from the file ID, so they are not repeated
- `d` file deleted: name

The commits form a chain. Replaying it gives the exact database image, byte for byte, so `random()`, the current time and autoincrement need no special care. Every commit is checked against the hash it recorded.

**Studies.** Private, named "Chess-DB log" or "Chess-DB files". Log blocks of several commits share a study, and so do small files, because Lichess allows only 30 new studies a day. One study belongs to one storage.

**Compression** comes before encryption, because encrypted data does not compress. Expanding is capped, so damaged data cannot fill memory.

## Rules for writing

1. Work out the change on a copy in memory. Nothing visible changes yet.
2. Refuse what is over a limit before contacting Lichess.
3. Note each block in the index as unconfirmed, then upload it.
4. Read it back from Lichess and compare every byte.
5. In one transaction, confirm the blocks in the index. Only now is the write reported as done and visible to readers.
6. On any failure, the write is dropped and its games are deleted. What cannot be deleted now stays on the unconfirmed list. It is ignored when opening and deleted before the next write.

What recovery reads is the same log that step 4 checked, so a write that was reported as done is never missing from recovery.

## Limits

Lichess is a free service run on donations. This project must stay a light, polite guest there.

What Lichess allows, per account: [1,000 imported games and 30 new studies a day](https://github.com/lichess-org/lila/blob/master/modules/web/src/main/Limiters.scala), and 64 chapters per study. Its [API rules](https://lichess.org/api) ask for one request at a time and a full minute of pause after a 429 reply. The whole server follows that, for all users together.

What this project allows. The server enforces all of it, for the dashboard and the API alike. Those marked * can be changed by the operator, in the environment.

| Limit | Default |
| --- | --- |
| One file, original size | 1 MiB (1,048,576 bytes) |
| Everything in one account * | 5 MiB (5,242,880 bytes) |
| Games per user in 24 hours * | 500 |
| Part of that a big file may use | 400, can be lowered by the user |
| Games in 24 hours, whole server * | 2,000 |
| Storages per account * | 5 |
| Open storages per account | 3 |
| Big files in progress per account | 1 |
| API requests per account and minute * | 60 |
| One database | 2 MiB |
| One SQL commit, compressed | 32 KiB |
| One SQL request | 5 seconds, 1,000 rows, 1 MiB of results |

- A file is refused while it is being read, before anything is staged or sent, whatever its `Content-Length` says.
- The account total counts original file sizes, files still waiting, the databases, and the SQL history kept for time travel. Space is reserved when an upload starts, and freed on failure, cancel or delete. Reading, exporting and deleting always work, also when the account is full.
- Daily limits count games sent, and deleting never gives them back. They are an estimate: the app cannot see what else the Lichess account does.
- When a daily limit is reached, big files wait and other writes are refused, with the time when there is room again.
- The operator can pause all Lichess traffic with one command, and suspend a user. A suspended user can still read and export, but not write.
- Everyone sees a fair-use notice at the first sign-in and must accept it before writing.
- Opening a storage reads its whole log, so it gets slower as history grows. There are no snapshots yet; see Ideas.

## Stages

### 1. Codec

Acceptance: every byte value, empty input and random multi-game data round-trip. Changed moves, missing, extra or reordered games, a wrong key, changed ciphertext and a decompression bomb are refused without partial output. Files made before compression still decode.

### 2. Storages

- Creating one makes a random 256-bit key, shown once with copy and download. The dashboard asks for a confirmation that it was saved. The server holds it in memory only while the storage is open. Locking, disconnecting Lichess or a restart forgets it.
- The storage ID is a fingerprint of the key, so a wrong key is recognised at once. The authenticated blocks prove it.
- Opening lists the account's "Chess-DB log" studies, reads those that belong to the storage or are unknown, and replays the log. That is also recovery: on a new server, connect the same account and enter the key. It costs no extra games.
- A missing or damaged commit stops the opening with a message. It never opens with part of the data as if it were whole.
- Deleting needs the name typed, works without the key, and removes only games this app created in that storage's studies. Lichess has no API to delete a study, so empty ones stay and are reused.
- A lost key cannot be recovered.

Acceptance: wrong key, lock, restart, two storages and two accounts stay separate, recovery on an empty data folder, a missing chapter, leftovers of a failed upload are ignored and removed.

### 3. SQL

- Any SQLite statement except attaching databases, transaction control, vacuum, and pragmas that change settings. One request is one transaction and one commit. Parameters are supported.
- Reads run on a copy and cost no games. Writes run one after another.

Acceptance: replay equals the original image, including `random()`, `datetime('now')`, autoincrement, schema changes, blobs and triggers. A failed statement, upload or read-back changes nothing. Blocked statements, the time, result and size limits.

### 4. Files

- One bucket per storage. Names have up to 512 bytes of UTF-8, with `/` for folders, and can be listed by prefix. Empty, `.` and `..` parts, backslashes and control characters are refused.
- Replacing uploads first and removes the old games after.
- Downloads are attachments with `nosniff` and a sandbox policy, so uploaded HTML or SVG never runs on the app's origin.
- Before uploading, the app shows the games needed and what is left today.

Acceptance: empty, binary and multi-study files, replace, failed replace, partial upload, 429 partway, daily limit, bad names.

### 5. API keys and clients

- One key per storage, random, shown once, kept only as a hash. It can be rotated and revoked. It goes in the `Authorization` header.
- It reaches that storage's SQL and files under `/api/v1/` and nothing else. If the storage is locked, the answer is `423`.
- Other websites cannot call the API from a browser.
- Clients for Go, JavaScript and Python.

Acceptance: scope, rotation, revocation, locked storage.

### 6. Dashboard

- Account overview: today's use against the limits, when it frees up, history, recent activity. Storage overview: sizes, games, tables, files, API use and links to the studies. SQL editor with tables and schema. Files. Game browser with the board and what each move carries. Old values, read only.
- Real numbers only. Light and dark, keyboard, phone width. Plain HTML, CSS and JavaScript.

Acceptance: every main flow in a browser at desktop and phone width with a clean console.

### 7. Hosted mode

- An explicit setting. It refuses to start without a public HTTPS address, a server secret and an allowlist of Lichess accounts.
- Sign-in with Lichess, no passwords. Sessions in `Secure`, `HttpOnly`, `SameSite` cookies that expire, stored as hashes. Requests that change something must come from the app's own origin.
- Every storage, file, job, key and number is looked up together with the signed-in account.
- Lichess tokens are encrypted at rest with the server secret. Storage keys stay in memory. Neither is ever logged.
- The limits above, the fair-use notice, suspending a user, and the pause switch.
- Users can delete their account and data, and read a short notice of what the server keeps.
- Health check, clean shutdown, backup and restore of the index, and a guide for one recommended free host. Nothing is deployed from this repository.

Acceptance: user A reaches nothing of user B by any route, sessions and forged requests, the allowlist, every limit exactly at and one over it, delete and upload again, suspension, the pause switch, startup refusal, then a security review.

### 8. Big files

- The user sends the file once. The server compresses, encrypts and cuts it into blocks once, and stages the encrypted blocks: in an S3-compatible bucket when hosted, in the data folder when local. Then a worker sends a pack every day within its share of the daily games, so that normal writes still work.
- Nothing needs the key or the user while sending, so it continues after a restart, with the storage locked. The last step, adding the file to the log, waits until the storage is open.
- Each block is marked before it is sent and read back after. After a crash, the worker looks on Lichess for the marked block before sending again, so none is missing or doubled.
- Until it is finished, the file downloads from staging and is marked as not fully on Lichess, and recovery elsewhere cannot restore it. The staged copy is deleted only after all blocks were read back again and the whole file's checksum matches.
- Users share the one connection to Lichess in turns, one block each. Pause, resume, cancel. Repeated refusals by Lichess pause the queue with a message.
- Files up to 16 KiB after compression are sent directly. Larger ones, up to the 1 MiB limit, take this way. The app shows the games and days first and asks for confirmation.

Acceptance, with a controlled clock and a fake S3 server: several days, the budget, restart partway, crash between upload and record, 429, cancel, a corrupted staged block, staging failures, a locked storage, fair turns, and the final check.

### 9. Time travel

- Pick a commit, open the database as it was then, run SELECTs, and see that commit's games. Restoring adds a new commit and erases nothing. All history is kept, back to the creation.
- Covers the database only. Games of deleted or replaced files are gone.

Acceptance: any earlier commit equals the image at that time; writes to it are refused; restore, then restore back.

### 10. NoSQL (later)

JSON documents in collections, as a layer over the SQL database, so that the log format stays the same.

## Out of scope

Open sign-up, billing, several Lichess accounts for one user, any way around Lichess limits, automated play, the S3 protocol as an API for users, and several server processes on one index. Local mode does not protect against programs running as the same user on the computer. In hosted mode, the operator could read an open storage from memory.

## Decisions

| Date | Decision | Reason |
| --- | --- | --- |
| 2026-12-30 | No Chess.com storage | Its public API is read-only, its rules require every move to be your own, and writing would need automated play |
| 2026-12-30 | Lichess studies | A documented API to import and export games, with private studies |
| 2026-12-31 | No project token; the server accepts this computer only (reverses the token per project) | It got in the way of one person on one computer. Still true for local mode |
| 2026-12-31 | Compress before encoding | Games are the scarce resource |
| 2026-12-31 | Lichess is the only storage (reverses local PGN files) | A local database already exists; the point is the games |
| 2026-12-31 | A key per storage, shown once and never saved (reverses an automatic key per account, which was planned but not built) | People choose what to open, and the index alone opens nothing |
| 2026-12-31 | Log database pages, not SQL text | Replaying text gives other results for random values and times |
| 2026-12-31 | Keep the full log, no snapshots | Needed for time travel, and a snapshot costs games |
| 2026-12-31 | No local value storage; old values are read only | Storages replace them |
| 2026-12-31 | A hosted mode for a few invited users (reverses "local toy for one person, no hosting") | Big files take days, so the sender must run all day |
| 2026-12-31 | Files up to 1 MiB (reverses 4 MiB) | A larger file would take months and put needless load on Lichess |
| 2026-12-31 | 5 MiB per account (reverses 10 MiB) | Little room for abuse |
| 2026-12-31 | Limits per user and for the whole server, a fair-use notice, suspension, a pause switch | This shows an idea and must not harm Lichess |
| 2026-12-31 | Big files wait in an S3 bucket when hosted (reverses the data folder for that mode) | The user sends the file once and leaves |

## Ideas, not scheduled

- Snapshots, so that opening a long history is faster. Must keep time travel.
- Sharing one storage with another person.
- Ask Lichess for permission before others use a hosted server; a draft is planned with stage 7.
