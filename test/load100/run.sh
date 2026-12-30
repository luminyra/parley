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
(cd ../.. && go build -o "$work/parley" ./cmd/parley && go build -o "$work/rtc" ./cmd/parley-rtc) & p2=$!; wait "$pid"; wait "$p2"
# Encode once. Clients loop VP8 frames without putting encoders into the measured SFU load.
clip(){ ffmpeg -nostdin -loglevel error -f lavfi -i "testsrc2=size=$2:rate=15" -t 4 -pix_fmt yuv420p -threads 2 -c:v libvpx -deadline realtime -cpu-used 6 -g 15 -b:v "$3" -minrate "$3" -maxrate "$3" -bufsize "$3" -f ivf "$work/$1.ivf"; };clip large 1280x720 1500k & p=$!;clip small 320x180 150k;wait "$p"
pw=$(openssl rand -hex 20); sec=$(openssl rand -hex 24)
docker network create --internal "$net" >/dev/null; made_net=1
pg=$(docker run -d --network "$net" --network-alias db --cpus .5 --memory 512m -e POSTGRES_PASSWORD="$pw" postgres:18-alpine); boxes+=("$pg")
# SFU and generator use distinct containers (and distinct CPU/memory budgets).
# Shared network namespace permits a loopback signal/media URL with no published ports.
mkdir "$work/stats"
rtc=$(docker run -d -v "$work/stats:/bench-stats" --network "$net" --cpus 2 --memory 1536m --ulimit nofile=65536:65536 -e PARLEY_RTC_KEY="$sec" -v "$work/rtc:/rtc:ro" alpine:3.23 /rtc);boxes+=("$rtc")
docker exec -d "$rtc" sh -c 'while :; do cat /sys/fs/cgroup/cpu.stat /sys/fs/cgroup/memory.stat >/bench-stats/tmp && mv /bench-stats/tmp /bench-stats/node; sleep .5; done'
for i in $(seq 1 40);do docker exec "$pg" pg_isready -q -h 127.0.0.1 && docker exec "$rtc" wget -qO /dev/null http://127.0.0.1:7880/ && break;sleep .5;done
envfile="$work/test.env";umask 077;printf '%s\n' "PARLEY_DATABASE_URL=postgres://postgres:$pw@db:5432/postgres?sslmode=disable" "PARLEY_RTC_KEY=$sec" "PARLEY_RTC_ADMIN_URL=http://127.0.0.1:7881" >"$envfile"; args=(--network "container:$rtc" --env-file "$envfile" --cpus .5 --memory 256m -v "$work/parley:/parley:ro")
docker run --rm "${args[@]}" alpine:3.23 /parley migrate; key=$(docker run --rm "${args[@]}" alpine:3.23 /parley app-create loadtest); back=$(docker run -d "${args[@]}" alpine:3.23 /parley serve);boxes+=("$back")
for i in $(seq 1 20);do docker exec "$rtc" sh -c 'wget -S -O /dev/null http://127.0.0.1:8080/ 2>&1 | grep -q 404' && break;sleep .3;done
mkdir "$work/fixtures";mv "$work/large.ivf" "$work/small.ivf" "$work/fixtures/";export LOAD_APP_KEY=$key
client=$(docker create --network "container:$rtc" --cpus 1.5 --memory 2g --ulimit nofile=65536:65536 -e LOAD_APP_KEY -e GOMEMLIMIT=1500MiB -e STEADY_SECONDS="$secs" -v "$work/stats:/bench-stats:ro" -v "$work/driver:/driver:ro" -v "$work/fixtures:/fixtures:ro" alpine:3.23 timeout "$((secs+180))" /driver);boxes+=("$client")
docker start -a "$client" || true
rc=$(docker inspect -f '{{.State.ExitCode}}' "$client")
if (( rc != 0 )); then
  for id in "$rtc" "$back" "$client"; do
    docker inspect -f 'status={{.State.Status}} exit={{.State.ExitCode}} oom={{.State.OOMKilled}}' "$id" >&2
  done
  docker logs --tail 30 "$rtc" >&2
  docker logs --tail 30 "$back" >&2
fi
exit "$rc"
