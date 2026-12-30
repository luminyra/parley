#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
export GOWORK=off CGO_ENABLED=0
: "${PARLEY_TEST_CHROME:=$(command -v chromium || command -v google-chrome || printf '%s' '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')}";export PARLEY_TEST_CHROME
[[ -x "$PARLEY_TEST_CHROME" ]] || { echo 'Set PARLEY_TEST_CHROME to a Chromium executable' >&2;exit 2; }
# Check modules, replacements and linked test dependencies.
check_dependencies(){ awk '/github[.]com\/livekit\/|internal\/media\/livekit$/{print;bad=1} END{exit bad}'; }
go list -m all | check_dependencies
go list -deps -test ./... | check_dependencies
work=$(mktemp -d);pg=;trap '[[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null; rm -rf "$work"' EXIT
export PARLEY_TEST_BIN="$work"
go build -o "$work/parley" ./cmd/parley & build=$!
go build -o "$work/parley-rtc" ./cmd/parley-rtc;wait "$build"
pw=$(openssl rand -hex 24);pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
export PARLEY_TEST_DATABASE="postgres://postgres:$pw@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
for _ in $(seq 1 50);do docker exec "$pg" pg_isready -q -h 127.0.0.1 && break;sleep .3;done
go test -v -count=1 -timeout=10m "$@" ./test/native
