#!/usr/bin/env bash
# 两个原生客户端 + 真实 Parley + 真实 parley-rtc + 一次性 PostgreSQL + 本机 TURN。
# 在 Mac 上以 Catalyst 运行：不开模拟器，不弹窗口，不用麦克风，不出声。
set -euo pipefail
apple=$(cd "$(dirname "$0")/../.." && pwd); root=$(cd "$apple/../.." && pwd)
export GOWORK=off CGO_ENABLED=0
work=$(mktemp -d); pg=; pids=()
finish() {
  for p in ${pids[@]+"${pids[@]}"}; do kill "$p" 2>/dev/null || true; done
  [[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null
  rm -rf "$work"
}
trap finish EXIT
cd "$root"
xcb() { (cd "$apple" && xcodebuild "$@" -scheme ParleyVoice-Package -destination 'platform=macOS,variant=Mac Catalyst' -derivedDataPath DerivedData) >"$work/xcode.log" 2>&1; }
# 编译互不相干，一起跑。
go build -tags parley_native -o "$work/parley" ./cmd/parley & a=$!
go build -o "$work/parley-rtc" ./cmd/parley-rtc & b=$!
go build -o "$work/turn" "$apple/Tests/live/turn.go" & c=$!
xcb build-for-testing & d=$!
wait $a; wait $b; wait $c; wait $d || { grep -E 'error:' "$work/xcode.log"; exit 1; }

port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
pw=$(openssl rand -hex 24)
pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
api=$(port) media=$(port) admin=$(port)
export PARLEY_DATABASE_URL="postgres://postgres:$pw@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
export PARLEY_MEDIA=native PARLEY_RTC_KEY; PARLEY_RTC_KEY=$(openssl rand -hex 32)
export PARLEY_LISTEN=127.0.0.1:$api PARLEY_RTC_LISTEN=127.0.0.1:$media PARLEY_RTC_ADMIN_LISTEN=127.0.0.1:$admin
export PARLEY_RTC_ADMIN_URL=http://127.0.0.1:$admin PARLEY_RTC_PUBLIC_URL=ws://127.0.0.1:$media/rtc/v1
export PARLEY_TURN_PASSWORD; PARLEY_TURN_PASSWORD=$(openssl rand -hex 12)
for _ in $(seq 1 60); do docker exec "$pg" pg_isready -q -h 127.0.0.1 && break; sleep .3; done
"$work/parley" migrate
key=$("$work/parley" app-create apple-live)
"$work/parley-rtc" & pids+=($!)
"$work/parley" serve & pids+=($!)
"$work/turn" >"$work/turn.url" & pids+=($!)
for p in "$api" "$media"; do for _ in $(seq 1 60); do nc -z 127.0.0.1 "$p" 2>/dev/null && break; sleep .1; done; done
for _ in $(seq 1 60); do [[ -s "$work/turn.url" ]] && break; sleep .1; done
[[ -s "$work/turn.url" ]] || { echo 'TURN 没有启动' >&2; exit 1; }

status=0
TEST_RUNNER_PARLEY_API=http://127.0.0.1:$api TEST_RUNNER_PARLEY_APP_KEY=$key \
TEST_RUNNER_PARLEY_TURN=$(cat "$work/turn.url") TEST_RUNNER_PARLEY_TURN_PASSWORD=$PARLEY_TURN_PASSWORD \
  xcb test-without-building -only-testing:ParleyVoiceTests/LiveTests || status=$?
grep -E '✔|✘|LiveTests.swift.*error:|\*\* TEST ' "$work/xcode.log" || tail -20 "$work/xcode.log"
# 用例被跳过也会「通过」，要确认真的跑了。
grep -q '✔ Test 双人通话' "$work/xcode.log" || status=1
exit $status
