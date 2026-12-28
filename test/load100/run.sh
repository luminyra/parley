#!/usr/bin/env bash
# Local-only. Disposable data and a private container network, no host ports.
set -euo pipefail
cd "$(dirname "$0")"
secs=${1:-30}; [[ $secs =~ ^[0-9]+$ ]] && ((secs>=10 && secs<=1800)) || { echo 'usage: run.sh [10..1800 steady seconds]' >&2; exit 2; }
work=$(mktemp -d); net="parley-load-$(basename "$work" | tr '[:upper:].' '[:lower:]-')"; boxes=(); made_net=0
clean(){ for id in "${boxes[@]:-}"; do [[ -z $id ]] || docker rm -fv "$id" >/dev/null 2>&1 || true; done; ((made_net==0)) || docker network rm "$net" >/dev/null; rm -rf "$work"; };trap clean EXIT; trap 'exit 130' INT TERM
arch=$(docker info --format '{{.Architecture}}'); case $arch in arm64|aarch64) arch=arm64;; x86_64|amd64) arch=amd64;; *) exit 2;; esac
export CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOWORK=off
go build -o "$work/driver" . & pid=$!
(cd ../.. && go build -o "$work/parley" ./cmd/parley) & p2=$!; wait "$pid"; wait "$p2"
# Encode once. SDKs loop VP8 frames without putting encoders into the measured SFU load.
clip(){ ffmpeg -nostdin -loglevel error -f lavfi -i "testsrc2=size=$2:rate=15" -t 4 -pix_fmt yuv420p -threads 2 -c:v libvpx -deadline realtime -cpu-used 6 -g 15 -b:v "$3" -minrate "$3" -maxrate "$3" -bufsize "$3" -f ivf "$work/$1.ivf"; };clip large 1280x720 1500k & p=$!;clip small 320x180 150k;wait "$p"
pw=$(openssl rand -hex 20); sec=$(openssl rand -hex 24)
docker network create --internal "$net" >/dev/null; made_net=1
pg=$(docker run -d --network "$net" --network-alias db --cpus .5 --memory 512m -e POSTGRES_PASSWORD="$pw" postgres:18-alpine); boxes+=("$pg")
# SFU and generator use distinct containers (and distinct CPU/memory budgets).
# Shared network namespace permits a loopback signal/media URL with no published ports.
cat >"$work/lk.yaml" <<YAML
port: 7880
prometheus_port: 6789
rtc: {tcp_port: 7881, udp_port: 7882, enable_loopback_candidate: true, use_external_ip: false}
room: {auto_create: false, enable_remote_unmute: false}
token_revocation: {enabled: true}
logging: {level: error}
keys: {bench: "$sec"}
webhook: {api_key: bench, urls: ["http://127.0.0.1:8080/hooks/livekit"]}
YAML
mkdir "$work/stats"
lk=$(docker run -d -v "$work/stats:/bench-stats" --network "$net" --cpus 2 --memory 1536m --ulimit nofile=65536:65536 -v "$work/lk.yaml:/cfg:ro" livekit/livekit-server:v1.14.1 --config /cfg);boxes+=("$lk")
docker exec -d "$lk" sh -c 'while :; do cat /sys/fs/cgroup/cpu.stat >/bench-stats/tmp && mv /bench-stats/tmp /bench-stats/cpu; sleep .5; done'
for i in $(seq 1 40);do docker exec "$pg" pg_isready -q -h 127.0.0.1 && docker exec "$lk" wget -qO /dev/null http://127.0.0.1:7880/ && break;sleep .5;done
envfile="$work/test.env";umask 077;printf '%s\n' "PARLEY_DATABASE_URL=postgres://postgres:$pw@db:5432/postgres?sslmode=disable" "PARLEY_LIVEKIT_KEY=bench" "PARLEY_LIVEKIT_SECRET=$sec" "PARLEY_LIVEKIT_HTTP=http://127.0.0.1:7880" "PARLEY_LIVEKIT_WS=ws://127.0.0.1:7880" >"$envfile"; args=(--network "container:$lk" --env-file "$envfile" --cpus .5 --memory 256m -v "$work/parley:/parley:ro")
docker run --rm "${args[@]}" alpine:3.23 /parley migrate; key=$(docker run --rm "${args[@]}" alpine:3.23 /parley app-create loadtest); back=$(docker run -d "${args[@]}" alpine:3.23 /parley serve);boxes+=("$back")
for i in $(seq 1 20);do docker exec "$lk" sh -c 'wget -S -O /dev/null http://127.0.0.1:8080/ 2>&1 | grep -q 404' && break;sleep .3;done
mkdir "$work/fixtures";mv "$work/large.ivf" "$work/small.ivf" "$work/fixtures/";export LOAD_APP_KEY=$key
client=$(docker create --network "container:$lk" --cpus 1.5 --memory 2g --ulimit nofile=65536:65536 -e LOAD_APP_KEY -e GOMEMLIMIT=1500MiB -e STEADY_SECONDS="$secs" -v "$work/stats:/bench-stats:ro" -v "$work/driver:/driver:ro" -v "$work/fixtures:/fixtures:ro" alpine:3.23 timeout "$((secs+180))" /driver);boxes+=("$client");docker start -a "$client";exit "$(docker inspect -f '{{.State.ExitCode}}' "$client")"
