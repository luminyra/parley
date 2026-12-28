#!/usr/bin/env bash
# Disposable dependencies, random loopback ports, no access to a configured deployment.
set -euo pipefail
cd "$(dirname "$0")/.."
pg=
trap '[[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null' EXIT
pw=$(openssl rand -hex 24)
pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
export PARLEY_TEST_DATABASE="postgres://postgres:$pw@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
for i in $(seq 1 60); do docker exec "$pg" pg_isready -h 127.0.0.1 -q && break; sleep .4; done
CGO_ENABLED=0 GOWORK=off go test -count=1 -timeout=60s -v "$@" ./...
