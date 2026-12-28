#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
export GOWORK=off CGO_ENABLED=0
: "${PARLEY_TEST_CHROME:=$(command -v chromium || command -v google-chrome || printf '%s' '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')}";export PARLEY_TEST_CHROME
[[ -x "$PARLEY_TEST_CHROME" ]] || { echo 'Set PARLEY_TEST_CHROME to a Chromium executable' >&2;exit 2; }
# Check actual linked package trees, not just source imports.
go list -tags parley_native -deps ./cmd/parley ./cmd/parley-rtc ./test/native | awk '/github.com\/livekit\/|internal\/media\/livekit$/{print;bad=1} END{exit bad}'
work=$(mktemp -d);pg=;trap '[[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null; rm -rf "$work"' EXIT
export PARLEY_TEST_BIN="$work"
go build -tags parley_native -o "$work/parley" ./cmd/parley & build=$!
go build -o "$work/parley-rtc" ./cmd/parley-rtc;wait "$build"
pw=$(openssl rand -hex 24);pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
export PARLEY_TEST_DATABASE="postgres://postgres:$pw@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
for _ in $(seq 1 50);do docker exec "$pg" pg_isready -q -h 127.0.0.1 && break;sleep .3;done
go test -tags parley_native -v -count=1 -timeout=90s ./test/native
