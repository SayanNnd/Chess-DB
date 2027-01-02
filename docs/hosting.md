# Hosting Chess-DB

The free hosted setup runs one Go service on Render, serves the dashboard on Vercel, and keeps the internal index and encrypted upload staging on Neon in Singapore. Lichess holds completed user data. The Go service uses PostgreSQL for accounts, sessions, API key validation, study references, usage, and upload progress. Users still run SQLite through the Chess-DB SQL API.

**Ask Lichess first.** Its rules do not clearly allow this use. A draft is [below](#message-to-lichess).

## Set up Neon

1. Use the Singapore project (`aws-ap-southeast-1`). Create a dedicated database for Chess-DB. Save the **direct** TLS connection URL from Neon Connect with `sslmode=require` or stronger. Chess-DB holds a PostgreSQL session lock so only one writer can run. Use the endpoint without `-pooler`.
2. Enable Neon Object Storage on the production branch and create a private bucket. Use the branch's S3 endpoint, signing region, access key ID, and secret access key. Use the region shown for the storage API, usually `ap-southeast-1`. Enter the HTTPS endpoint without a bucket name or path.
3. Use the same branch for PostgreSQL and Object Storage. Keep the connection URL and S3 credentials private.

## Set up Render

Create a **Free** Go Web Service in **Singapore**. Import [render.yaml](../render.yaml) as a Blueprint or use these settings for a manually created service:

| Setting | Value |
| --- | --- |
| Build command | `mkdir -p build && CGO_ENABLED=0 go build -trimpath -o build/chessdb ./cmd/chessdb` |
| Start command | `sh deploy/render-start.sh` |
| Health check | `/healthz` |
| Auto-deploy | Off |

Render provides `PORT`. The start script runs Chess-DB in hosted mode on `0.0.0.0:$PORT`. Use the Go toolchain version in [go.mod](../go.mod). If the first start is missing the Vercel or Render URL, set the variables once you have both hostnames and retry.

| Render environment variable | Value |
| --- | --- |
| `DATABASE_URL` | Direct Neon TLS URL |
| `CHESSDB_PUBLIC_URL` | Exact Vercel production URL, such as `https://your-chess-db.vercel.app` |
| `CHESSDB_PROXY_HOST` | Exact Render hostname, such as `your-chess-db.onrender.com`, with no scheme or port |
| `CHESSDB_SECRET` | Stable server secret of at least 32 random characters |
| `CHESSDB_ALLOW` | Optional comma-separated Lichess usernames. Leave this unset or empty for open sign-in. |
| `CHESSDB_S3_ENDPOINT` | Neon branch's HTTPS S3 endpoint |
| `CHESSDB_S3_REGION` | S3 signing region from Neon |
| `CHESSDB_S3_BUCKET` | Private staging bucket name |
| `CHESSDB_S3_KEY_ID` | Neon S3 access key ID |
| `CHESSDB_S3_SECRET` | Neon S3 secret access key |

[deploy/chessdb.env.example](../deploy/chessdb.env.example) also lists the optional limits. Keep real values in Render's environment settings. Changing the server secret requires users to reconnect to Lichess.

The first start creates the versioned PostgreSQL schema. Leave the destination empty until restore if you plan to import a local backup. The backend accepts the Vercel host and the configured Render host. Browser API requests still use the Vercel origin, redirects still use the Vercel callback, and forwarded host headers have no effect.

## Set up Vercel

Use a Hobby project for personal, non-commercial hosting. Import this repository, select **Other**, and leave the build command unset. [vercel.json](../vercel.json) points Vercel at `internal/server/web`. Replace every occurrence of `render-origin.example.invalid` with the Render hostname before deployment. The API, OAuth callback, and health check forward to Render. The frontend and `/docs` are served by Vercel. Apply backend changes on Render before frontend changes that depend on them.

Open the production Vercel URL and check `/healthz`, the homepage, and `/docs`. After agreeing on use with Lichess, sign in with a Lichess account. Any account can sign in by default and must accept the fair-use notice before writing. Remove `CHESSDB_ALLOW` from an existing deployment to open sign-in. Refresh to check the session, then exercise the API, a small SQL change, and an encrypted queued upload. The OAuth callback must use `https://YOUR-VERCEL-HOST/lichess/callback`. The configured browser-origin check applies to Vercel previews too.

## Running it

Use one active Render instance. The PostgreSQL session lock prevents a second server from opening the same index. Render's overlapping deploys can fail while the old server holds this lock. To update using a replacement service, suspend the old service first. Set the replacement's `CHESSDB_PROXY_HOST` to its Render hostname, verify `/healthz`, then point the Vercel rewrites at it and verify sign-in through Vercel. Keep the same Vercel URL, PostgreSQL database, bucket, and server secret.

Render Free sleeps after 15 minutes without inbound traffic. The queue pauses while it sleeps and resumes when the service wakes. A file's final commit can wait for the storage to be opened or accessed by API key. [Render Free limits](https://render.com/docs/free)

Neon Free has separate compute and storage limits. Postgres and Object Storage share the monthly public-egress allowance. An awake worker checks PostgreSQL periodically, which can consume compute hours even when it has little work. Review Neon usage and Render instance hours before inviting more users. [Neon plan limits](https://neon.com/docs/introduction/plans)

With the same direct `DATABASE_URL` injected into your shell, run the built binary to administer the hosted index. Local commands continue to use SQLite when the variable is unset.

```text
chessdb admin users
chessdb admin pause
chessdb admin resume
chessdb admin suspend USER
chessdb admin unsuspend USER
```

### Backup and restore

```text
chessdb backup NEW_DIR
chessdb restore-index BACKUP_DIR
```

On PostgreSQL, `backup` writes a consistent SQLite archive at `NEW_DIR/index.db`. It omits Lichess tokens and sessions. The archive contains metadata, usage, job records, and the encrypted copies of storage keys used by API clients. Keep it private. Back up referenced staging objects separately if you need to recover queued files after they have been deleted from the bucket.

To import an upgraded local SQLite backup or a PostgreSQL backup, stop the destination server and set `DATABASE_URL` to an empty PostgreSQL database. Set the Neon S3 variables if the backup contains queued jobs. Copy the matching encrypted objects to the same keys under `chess-db/` before restoring. The command verifies their presence and refuses to overwrite existing index data. If you only need confirmed Lichess data, finish or cancel queued local uploads before backing up. Users sign in again after restore. They can reopen existing storages with their keys, and existing API keys can be used again once Lichess is connected.


## How many people

What Lichess counts, from its [source code](https://github.com/lichess-org/lila/blob/master/modules/web/src/main/Limiters.scala):

- Importing games: 1,000 a day **per user**.
- New studies: 30 a day **per user**.
- Downloading: two at a time, also per user when signed in.
- Its [API rules](https://lichess.org/api) ask for one request at a time, and a pause of a minute after a refusal. There may be other limits per address in front of the site that are not in the source code.

So the daily limits belong to each user's own account, but the pace belongs to the server. Chess-DB sends one request at a time for everyone together.

There is no shared daily cap by default. For 60 accounts, the individual limits add up to 60,000 games per rolling 24 hours. Actual throughput depends on Lichess response times and rate limits. Agree on the intended load with Lichess before inviting users. Set `CHESSDB_GAMES_PER_SERVER` if you need a shared ceiling.

## What was checked for security

Reviewed on 31 December 2026, with tests in `internal/server/hosted_test.go`:

- One user reaches nothing of another, by any route or ID.
- Sessions are random, stored as hashes, end after 14 days, and live in a `Secure`, `HttpOnly`, `SameSite=Strict` cookie. Changes must come from the app's own address.
- Sign-in uses PKCE and is tied to the browser that started it.
- Lichess tokens are encrypted in the index. API keys are kept only as hashes. A storage key is in memory while it is used, and on disk only as a copy that needs the API key to open.
- Uploaded files are always downloads, in a sandbox, so they cannot run as part of the site.
- SQL runs in memory without access to files, other databases or extensions, with limits on time, memory and results.

Found in that review and fixed: strangers could make the server send any number of sign-in requests to Lichess (now 10 a minute); signed-in users could make it read from Lichess without a limit (now 60 a minute); two uploads at the same moment could both start a big file; and deleting an account while something was being written could leave rows behind.

What stays true:

- **You, the operator, could read a storage while it is open or a program uses it**, because its key is in the server's memory. Tell your users.
- Whoever has the machine and the server secret has the Lichess tokens, which can read and write studies, nothing else.
- Anyone can fill the 10 sign-ins a minute and so keep others from signing in. People who are signed in notice nothing.
- This is a careful review by its authors, not an outside audit.

## Message to Lichess

Send it yourself, from your own address, to `contact@lichess.org`, the contact in the [API description](https://github.com/lichess-org/api/blob/master/doc/specs/lichess-api.yaml).

> Subject: May a small hobby project keep data in private studies?
>
> Hello,
>
> I made Chess-DB, a free, source-available experiment at https://github.com/SayanNnd/Chess-DB. It encodes small databases and files as legal chess games, and keeps them in private studies on the user's own Lichess account, with the study API and OAuth (study:read and study:write). It plays no games and never touches ratings, chat or other users.
>
> I would like to run it on one small server with Lichess sign-in open to anyone, and want to ask before I do. I can limit sign-in to a few people if you prefer.
>
> What it would send at most:
>
> - Up to 1,000 games and 28 new studies per user in 24 hours, in batches of up to 63 games.
> - No shared daily limit by default. Sixty accounts using their full quotas would import 60,000 games in 24 hours. I can set a lower shared limit if needed.
> - Each batch needs an import and a verification read. Small writes and reads of stored data can add many requests.
> - always one request at a time for the whole server, with a full minute of pause after a 429
> - 5 MB of data per user in total, which is at most about 55,000 games
>
> All requests have the User-Agent "Chess-DB (+https://github.com/SayanNnd/Chess-DB)". I can stop all traffic with one command. Studies are private, and games are deleted again when a user deletes their data. The API cannot delete the empty studies themselves.
>
> Is this fine with you? If so, would you like lower limits, or another way to do it?
>
> Thank you for Lichess.

