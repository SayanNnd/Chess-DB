# Chess_DB build plan

Build a self-hosted Go key-value service that other projects can use over HTTP. Each project gets its own keys. Chess moves carry the values, and a local index maps each key to its games.

First prove that a file can survive a round trip through legal chess moves. Encode a small file into one or more games, export them as Portable Game Notation (PGN), then recover the exact bytes from the moves alone.

Build the backend in Go. Use `github.com/corentings/chess/v2` for legal moves and PGN handling. Keep encoding and decoding in a Go package so the first offline CLI only handles arguments and file I/O.

Keep the original file. Game histories may be public, modified, or unavailable.

## 1. Prove the move mapping

Start each game from the standard position. Before every half-move, sort all legal moves lexicographically by their lowercase UCI strings, including promotion suffixes. Both encoder and decoder must build this list from the same position.

For N legal moves, use the largest k such that 2^k ≤ N. Read k bits, most significant bit first, and play the move at that zero-based index. To decode, recover the index and emit exactly k bits, preserving leading zeros. Reject indices outside the first 2^k moves.

The starting position has 20 legal moves. Each of the first 16 carries four bits. For example, `0011` selects index 3, or `b1c3`. A forced move carries zero bits. Check for game end before calculating k.

**First test** — Encode all 16 opening values and recover each from its PGN. Check forced moves, castling, en passant, and promotions using known positions.

## 2. Round-trip a file

Prepend a fixed header to the raw bytes in this order.

| Field | Size | Purpose |
| --- | ---: | --- |
| ASCII `CDB1` | 4 bytes | Identify format and version |
| Payload length | 8 bytes | Unsigned big-endian byte count |
| CRC32 of payload | 4 bytes | Unsigned big-endian corruption check |

Encode the header and payload as one continuous bitstream. If a game ends automatically or reaches 200 half-moves, start a fresh game with the next unread bit. Pad only the final move with zeros. Write games in order to one PGN file. Use `*` for unfinished games. Keep all data out of comments and tags.

Decode mainline moves in file order, resetting the board between games. Validate the header, exact payload length, final padding, and checksum. Reject parse errors, illegal moves, unexpected starting positions, truncation, and extra moves or games. Write the output only after validation and refuse to overwrite an existing file.

Proposed CLI for the first demo

```text
go run ./cmd/chessdb encode sample.bin games.pgn
go run ./cmd/chessdb decode games.pgn recovered.bin
```

**Acceptance** — Recover empty input, text, leading zeros, all 256 byte values, and random multi-game files byte for byte. Force an early game ending and a mid-byte game boundary. Remove comments, change player tags, and reformat the PGN to verify the moves suffice. Corrupt a move, drop a game, or swap distinct games and verify the test files fail without writing output.

## 3. Test Chess.com history compatibility

First, replay a manually downloaded Chess.com PGN to check parsing. An ordinary game tests import only. A full storage test requires both sides to follow the encoded sequence.

Check current Chess.com rules and available export options before any live test. Proceed only if the platform explicitly permits the proposed setup with both participants' consent. Skip matchmaking and automated play. If no permitted route exists, keep the experiment local.

For a permitted test, encode a short public message, export the resulting games from history, restore their original order, and decode the exported moves in a fresh process. Compare recovered bytes with the original. Record game count, half-moves, payload bytes per game, and total PGN size. Report live storage as verified only if that export round trip succeeds.

## 4. Expose a reusable REST API

Build this phase once the offline round trip passes. Reuse the Go codec and store PGNs locally so other projects can integrate even if live writes remain unavailable.

| Request | Behavior |
| --- | --- |
| `PUT /v1/keys/{key}` | Store the raw request body and its content type. Return `201` on creation or `204` on replacement. |
| `GET /v1/keys/{key}` | Return the decoded bytes and original content type, or `404` for an unknown key. |
| `DELETE /v1/keys/{key}` | Remove the index entry and return `204`. Published games remain accessible. |

Issue a random bearer token per project. Store only token hashes, support revocation, and derive the project from the authenticated token. Reject missing or invalid credentials with `401`. Require HTTPS outside localhost. Keep tokens on application servers and out of logs. Authentication cannot hide public game data. Use only non-sensitive test values.

Accept keys matching `[A-Za-z0-9._:-]{1,128}` except `.` and `..`. Reject malformed keys and enforce a request size limit before encoding. Generate storage IDs independently of user keys.

### Index and recovery

Use SQLite to map each (project ID, key) pair to a content type, payload digest, and ordered list of local PGN references or verified Chess.com game IDs. Back up the index alongside local PGNs. Game moves alone cannot recover project names or keys.

On PUT, write a fresh set of games, read them back, and verify the decoded bytes before replacing the mapping in one transaction. A failed write leaves the previous value readable. The last committed write wins. On GET, replay games in indexed order and verify the digest. Return an error if any game is missing or corrupt. Never return partial data.

Enable Chess.com writes only after verifying a permitted end-to-end write path. A successful manual export alone does not establish automated write access. Never report local writes as saved to Chess.com.

## 5. Verify cross-project integration

Publish the HTTP contract and a small example that stores and retrieves JSON under `user:123`. Run it from two independent clients, such as Go and JavaScript, without chess dependencies. Add Go, JavaScript, and Python SDKs after the HTTP contract stabilizes.

**Acceptance** — Two projects can store different values under the same key and retrieve them after a service restart. Verify that replacing or deleting one leaves the other intact, revoked tokens fail, interrupted writes preserve the previous value, and a missing game produces an error.
