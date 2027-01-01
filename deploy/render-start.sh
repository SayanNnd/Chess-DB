#!/bin/sh
set -eu

: "${PORT:?Render must provide PORT}"
: "${DATABASE_URL:?Set the Neon PostgreSQL connection URL}"
: "${CHESSDB_PROXY_HOST:?Set the Render service hostname}"
: "${CHESSDB_S3_ENDPOINT:?Set the Neon branch storage endpoint}"
: "${CHESSDB_S3_REGION:?Set the Neon S3 signing region}"
: "${CHESSDB_S3_BUCKET:?Set the private staging bucket}"
: "${CHESSDB_S3_KEY_ID:?Set the Neon storage key ID}"
: "${CHESSDB_S3_SECRET:?Set the Neon storage secret}"

exec ./build/chessdb serve -hosted -addr "0.0.0.0:$PORT"
