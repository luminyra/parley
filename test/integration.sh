#!/usr/bin/env bash
# Disposable dependencies, random loopback ports, no access to a configured deployment.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d); pg=; lk=
cleanup(){ [[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null; [[ -z "$lk" ]] || docker rm -fv "$lk" >/dev/null; rm -rf "$tmp"; }; trap cleanup EXIT
pw=$(openssl rand -hex 24); export PARLEY_TEST_SECRET=$(openssl rand -hex 32)
cat > "$tmp/livekit.yaml" <<YAML
port: 7880
rtc: {node_ip: 127.0.0.1, tcp_port: 7881, udp_port: 7882}
room: {auto_create: false, enable_remote_unmute: false}
token_revocation: {enabled: true}
keys: {testkey: "$PARLEY_TEST_SECRET"}
YAML
pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
lk=$(docker run --rm -d -p 127.0.0.1::7880 -v "$tmp/livekit.yaml:/config.yaml:ro" livekit/livekit-server:v1.14.1 --config /config.yaml)
export PARLEY_TEST_DATABASE="postgres://postgres:$pw@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
export PARLEY_TEST_MEDIA="http://$(docker port "$lk" 7880/tcp)"
for i in $(seq 1 60); do if docker exec "$pg" pg_isready -h 127.0.0.1 -q && curl -fsS --max-time 1 "$PARLEY_TEST_MEDIA/" >/dev/null 2>&1; then break; fi; sleep .4; done
CGO_ENABLED=0 GOWORK=off go test -count=1 -timeout=60s -v ./...
