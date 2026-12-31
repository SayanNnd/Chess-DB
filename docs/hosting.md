# Hosting Chess-DB

How to run Chess-DB as a small public server for a few people you invite. Nothing here has been done for you: no server exists, and no account was made. Prices and limits were checked on 31 December 2026 and can change.

**Ask Lichess first.** Its rules do not clearly allow this use. A draft message is [below](#message-to-lichess). Until they agree, use the local mode.

## What you need

| Thing | Recommendation | Why |
| --- | --- | --- |
| A computer that is always on | One [Oracle Cloud Always Free](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm) virtual machine, shape `VM.Standard.E2.1.Micro` | It does not sleep, and has a real disk and 1 GB of memory. Chess-DB uses about 14 MB when idle, and limits SQL to 128 MB. |
| A bucket for waiting files | [Backblaze B2](https://www.backblaze.com/cloud-storage/pricing) | The first 10 GB are free, it has an [S3 API](https://www.backblaze.com/docs/cloud-storage-call-the-s3-compatible-api), and its [sign-up](https://www.backblaze.com/sign-up/b2-cloud-storage-backup-archive) asks for no card. |
| A name for HTTPS | [DuckDNS](https://www.duckdns.org/), or a domain you own | Free. [Caddy](https://caddyserver.com/docs/quick-starts/reverse-proxy) then gets the certificate by itself. |

Things to know about Oracle:

- Most people need a [phone number and a credit card](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier.htm) to sign up. Oracle says that the card is not charged unless you upgrade.
- It gives 200 GB of disk and 10 TB of outgoing data a month. Chess-DB sends a few MB a day.
- **It may take back a machine that is idle**, which it defines as low processor and network use over 7 days. Chess-DB is idle most of the time, so this can happen. Finished data is safe on Lichess, but the index and files still waiting would be gone, so make [backups](#backup-and-restore).
- The free machine can only be made in your home region, which you choose once.

Others that were checked:

| Service | Problem |
| --- | --- |
| [Render, free](https://render.com/docs/free) | Sleeps after 15 minutes without visitors, and has no lasting disk. |
| [Google Cloud e2-micro](https://docs.cloud.google.com/free/docs/free-cloud-features) | A good second choice: always on, with a disk. But its price list has [$0.005 an hour for a public IPv4 address](https://cloud.google.com/vpc/pricing), about $3.60 a month, and names no exception for the free machine. It also needs a billing account. |
| [Cloudflare R2](https://developers.cloudflare.com/r2/pricing/) as the bucket | 10 GB free and works too, but you must [go through a checkout](https://developers.cloudflare.com/r2/get-started/) first. |

The bucket is optional. Without it, waiting files stay on the machine's disk, encrypted the same way. A bucket means that losing the machine does not lose them, as long as you also have a backup of the index.

## What you create

1. An Oracle Cloud account and one virtual machine with Ubuntu.
2. A DuckDNS name that points to the machine's public address.
3. A Backblaze account, a **private** bucket, and an application key that can read and write **that bucket only**. In the bucket's lifecycle settings choose [Keep only the last version](https://www.backblaze.com/docs/cloud-storage-lifecycle-rules). Otherwise deleted files stay there as hidden versions.

Lichess needs no registration. The app signs in with its public OAuth flow, which has no client secret.

Keep the bucket key and the server secret out of chats, screenshots and Git.

## Settings

They come from the environment. [deploy/chessdb.env.example](../deploy/chessdb.env.example) has all of them.

| Variable | Needed | Value |
| --- | --- | --- |
| `CHESSDB_PUBLIC_URL` | yes | `https://YOUR-NAME.duckdns.org` |
| `CHESSDB_SECRET` | yes | At least 32 random characters: `openssl rand -base64 32`. It encrypts the Lichess tokens in the index. If you lose or change it, everyone signs in again. |
| `CHESSDB_ALLOW` | yes | Lichess usernames that may sign in, separated by commas |
| `CHESSDB_S3_ENDPOINT` | for a bucket | From the bucket's page, such as `https://s3.us-east-005.backblazeb2.com` |
| `CHESSDB_S3_REGION` | for a bucket | The middle part of that address, such as `us-east-005` |
| `CHESSDB_S3_BUCKET` | for a bucket | The bucket's name |
| `CHESSDB_S3_KEY_ID`, `CHESSDB_S3_SECRET` | for a bucket | The application key |
| `CHESSDB_GAMES_PER_USER` | no | 1,000 per rolling 24 hours, also the maximum. Large files share this allowance. |
| `CHESSDB_GAMES_PER_SERVER` | no | 0 disables the shared cap (default). Set at least 63 to cap all users together. |
| `CHESSDB_ACCOUNT_BYTES` | no | 5242880 |
| `CHESSDB_STORAGES` | no | 5 per account |
| `CHESSDB_REQUESTS` | no | 60 API requests, and 60 reads from Lichess, per account and minute |

Without the first three, the server refuses to start in hosted mode.

## Steps

**1. Build on your own computer.** The small machine has too little memory to compile comfortably. In the repository folder, with PowerShell:

```powershell
$env:GOOS = 'linux'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
go build -trimpath -ldflags '-s -w' -o chessdb-linux ./cmd/chessdb
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
scp chessdb-linux deploy/chessdb.service deploy/chessdb.env.example deploy/Caddyfile ubuntu@ADDRESS:
```

For an Arm machine use `arm64`.

**2. Open the ports.** Allow TCP 80 and 443 from everywhere, in the machine's security list in the Oracle console. Oracle's Ubuntu images also have a firewall of their own:

```bash
sudo iptables -I INPUT -p tcp -m multiport --dports 80,443 -j ACCEPT
sudo netfilter-persistent save
```

Keep port 8347 closed. Only Caddy talks to it.

**3. Install**, on the machine:

```bash
sudo install -m 755 chessdb-linux /usr/local/bin/chessdb
sudo install -m 600 chessdb.env.example /etc/chessdb.env
sudo nano /etc/chessdb.env        # fill in the settings; delete the S3 lines if you use no bucket
sudo install -m 644 chessdb.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now chessdb
curl http://127.0.0.1:8347/healthz   # {"ok":true}
```

**4. HTTPS.** [Install Caddy](https://caddyserver.com/docs/install#debian-ubuntu-raspbian), put your name in the `Caddyfile`, then:

```bash
sudo install -m 644 Caddyfile /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

**5. Try it.** Open your address, sign in with Lichess, make a storage and save its key. Then restart the server with `sudo systemctl restart chessdb` and open the storage again with the key.

Before you invite others: check that an account that is not on the list is turned away, that `http://` goes to `https://`, and that `http://ADDRESS:8347` does not answer.

## Running it

```bash
C="sudo chessdb admin -data /var/lib/private/chessdb"
$C users              # everyone's use today
$C pause              # stop all traffic to Lichess now, also while the server runs
$C resume
$C suspend NAME       # NAME can still read and export, but not write
$C unsuspend NAME
sudo journalctl -u chessdb   # the log holds no keys or tokens
```

To invite or remove someone, change `CHESSDB_ALLOW` and restart. A restart locks all storages in the dashboard, and people open them again with their keys. Programs with an API key and big files go on without that.

To update, build again, copy the file over `/usr/local/bin/chessdb`, and restart.

Watch `https://YOUR-NAME.duckdns.org/healthz` with any uptime service you like.

### Backup and restore

```bash
sudo chessdb backup -data /var/lib/private/chessdb /root/chessdb-$(date +%F)
```

This works while the server runs. The copy leaves out the Lichess tokens and sessions, so everyone signs in again after a restore. To restore, stop the server, put the copy in place of `/var/lib/private/chessdb`, and start it. Keep a copy on another computer, and keep it private: it holds the storage keys, each sealed with its API key.

Without a backup nobody loses finished data: each user signs in on the new server and enters their storage key. Files still waiting are lost, and so are the counts of today's games.

Never run two servers on the same storages at once.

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
> I made Chess-DB, a free and open source experiment: https://github.com/SayanNnd/Chess-DB. It encodes small databases and files as legal chess games, and keeps them in private studies on the user's own Lichess account, with the study API and OAuth (study:read and study:write). It plays no games and never touches ratings, chat or other users.
>
> I would like to run it on one small server for a few invited people, and want to ask before I do. If it is not welcome, I will not run it.
>
> What it would send at most:
>
> - Up to 1,000 games and 28 new studies per user in 24 hours, in batches of up to 63 games.
> - No shared daily limit by default. With 60 invited accounts the maximum would be 60,000 games per day. I can set a lower shared limit if needed.
> - Each batch needs an import and a verification read. Small writes and reads of stored data can add many requests.
> - always one request at a time for the whole server, with a full minute of pause after a 429
> - 5 MB of data per user in total, which is at most about 55,000 games
>
> All requests have the User-Agent "Chess-DB (+https://github.com/SayanNnd/Chess-DB)". I can stop all traffic with one command. Studies are private, and games are deleted again when a user deletes their data. The API cannot delete the empty studies themselves.
>
> Is this fine with you? If so, would you like lower limits, or another way to do it?
>
> Thank you for Lichess.

