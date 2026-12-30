# Chess-DB plan

A toy for one person: a small server on your own computer that stores text and files as encrypted chess games in private studies on your own Lichess account. A local index remembers which games belong to what. Replaying the moves gives back the exact bytes.

## Scope

- **Lichess is the only storage.** There are no local game files and no local cache. Without a connected account, the app shows Connect Lichess first and writes fail with a clear message.
- **Values**: short text or data under a key.
- **Files**: named buckets that hold files, like a small S3. Not the S3 protocol.
- **Compression** before encoding, because games are the scarce resource.
- **One encryption key per Lichess account**, made automatically.
- **No login or token**: the server listens on this computer only.
- **A database console** in the browser, with the chess games shown beside the data.

Out of scope: passwords, hosting, using several accounts at once, S3 signatures, public links, versions, permissions, automated play, and any way around Lichess limits.

## 1. Codec

Start each game from the standard position. Before every half-move, sort all N legal moves by lowercase UCI text. With the largest k such that 2^k <= N, read k bits, most significant first, and play the move at that index. Decoding recovers the index and emits exactly k bits. A game that ends, or reaches 200 half-moves, is followed by a new one. Zeros pad the last move only.

The stream starts with a 16-byte header.

| Field | Size | Purpose |
| --- | ---: | --- |
| Format | 4 bytes | `CDB1` plain, `CDB2` compressed, `CDB3` encrypted |
| Stored length | 8 bytes | Big-endian count of the bytes that follow the header |
| CRC32 | 4 bytes | Of the original bytes, or of the encrypted bytes for `CDB3` |

Compression is DEFLATE, used only when the result is smaller. `CDB3` holds a 12-byte nonce, then an AES-256-GCM box around one byte that says whether the content is compressed, and the content. That adds 29 bytes. Compression comes first, because encrypted data does not compress.

Values over 1 MiB are not compressed, and decoding refuses to expand past 1 MiB, so a damaged or hostile stream cannot fill memory. Decoding rejects illegal moves, moves outside the first 2^k, wrong lengths, non-zero padding, extra data, a wrong checksum and a failed authentication. Partial data is never returned. All three formats stay readable.

## 2. Storage on Lichess

Values and files take one path:

1. Compress, encrypt and encode. Refuse anything over 64 KiB after that, before contacting Lichess.
2. Compare the games needed with what is left of the daily estimate. Refuse what does not fit.
3. Upload up to 60 games per private study, as many studies as needed. Lichess allows 64 chapters, and a new study already holds an empty one.
4. Read every study back, decode, and compare with the original bytes.
5. Only then switch the index in one transaction. A failed upload or replacement keeps the old content.
6. Delete the games that the index no longer names.

Every study the app creates is recorded before use. One that no entry names is free to reuse, and is marked when it may still hold games. The mark makes any interrupted upload, replacement or deletion cleanable later: the next write, or **Clean up** in the app, deletes our games from marked studies. The app never touches studies it did not create, or chapters it did not add. Lichess has no API to delete a study, so empty ones stay and are reused.

Deleting removes the entry first, then the games. If Lichess cannot be reached, the games wait for Clean up.

### Limits

Lichess allows [1,000 imported games and 30 new studies a day](https://github.com/lichess-org/lila/blob/master/modules/web/src/main/Limiters.scala) per account, and 64 chapters per study. One request runs at a time, with a full minute of pause after a rate limit reply.

A game carries about 97 bytes, so a day holds about 95 KiB. The cap of 64 KiB is about 670 games in 12 studies: one such file fits in a day with room for small ones, and replacing it takes a second day. Before compression the cap is 1 MiB.

The app counts its own uploads over the last 24 hours and shows them as an estimate, since it cannot see Lichess's counter or other use of the account. The count is kept across accounts, so switching accounts does not reset it.

## 3. Accounts and keys

- An entry belongs to the Lichess account it was stored on, by account ID. The app lists and changes only those of the connected account. Reconnecting an account brings its entries back.
- The first write for an account makes a random 256-bit key in `account-<id>.key` in the data folder. It is never logged, sent to Lichess or committed.
- The index stores a fingerprint of the key with each encrypted entry. If the key is missing or another one is in its place, reading and writing stop with a clear message, and no new key is made while encrypted entries exist.
- The key can be exported and imported in the app. An import for another account, over a different key, or that does not match the stored entries is refused.
- Entries from before encryption stay readable, are marked "Not encrypted", and are encrypted when replaced.
- Uploaded games carry no key, name or bucket.

This protects games that someone else gets hold of. It does not protect against a person or program using the same computer account, or holding a copy of the data folder, which includes the key.

## 4. Buckets and files

- A bucket name has 3 to 63 lowercase letters, digits or hyphens, and starts and ends with a letter or digit.
- A file name has up to 512 bytes of UTF-8. `/` makes folders, and files can be listed by prefix. Empty, `.` and `..` parts, backslashes and control characters are refused.
- The index keeps name, content type, size, stored size, time and SHA-256. A file is an entry with the key `bucket/name`, which cannot clash with a value because value keys have no `/`.
- Uploading to an existing name replaces the file; the app asks first.
- A bucket that still holds files cannot be deleted.
- Downloads are always attachments with `nosniff` and a sandbox policy, so an uploaded HTML or SVG file never runs on the app's origin.

## 5. Server and app

- Loopback only, with checks on the host name and the origin of browser requests.
- `chessdb` without arguments starts the server and opens the browser. If it is already running, it only opens the browser.
- The app is a console: a sidebar with Values, Files and Lichess and today's use; a table that can be searched and sorted; and a panel with the content, details, actions, and the replay board with the bits each move carries.
- `chessdb backup` copies the index and the keys. The games stay on Lichess, and the Lichess login is left out. Restoring means starting with that folder and connecting the same account.
- An index from an earlier version is upgraded on first start, after saving a copy. Each entry goes to the account recorded for its study. Entries whose account is unknown, and values that an earlier version kept in local files, are left in place and named in a message.

## 6. Checks

Automated tests use a fake Lichess server, never the real one: all formats, corruption, a decompression bomb, wrong and missing keys, two accounts, a file over several studies, binary and empty files, replacing, partial uploads, a rate limit partway, the daily limit, bad names, a bucket with files, backup and restore, upgrades, and requests from other websites.

## Chess.com

Not used. Its public API is read-only, its rules require every move to be your own, and writing would need automated play. The offline tools can still check that a downloaded Chess.com PGN parses.

## Later, if wanted

Rebuilding a lost index from the studies alone. The games carry no key, file name, bucket or content type today.
