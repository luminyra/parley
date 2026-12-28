#!/usr/bin/env bash
# No remote tag or upload. The consumer resolves both versioned modules from an
# ephemeral file proxy, without a workspace or a consumer-side replace.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
# Use the resolved toolchain rather than shims which can reset proxy/cache env.
goroot=$(go env GOROOT)
export PATH="$goroot/bin:$PATH"
export GOWORK=off CGO_ENABLED=0
work=$(mktemp -d)
pg=
control=
node=
cleanup() {
  for pid in "$control" "$node"; do if [[ -n $pid ]]; then
    kill "$pid" 2>/dev/null || :
    wait "$pid" 2>/dev/null || :
  fi; done
  [[ -z $pg ]] || docker rm -fv "$pg" >/dev/null
  chmod -R u+w "$work"
  rm -rf "$work"
}
trap cleanup EXIT
(cd sdk && go mod download all)
go build -tags parley_native -o "$work/parley" ./cmd/parley &
build=$!
go build -o "$work/parley-rtc" ./cmd/parley-rtc
wait "$build"
cache=$(go env GOMODCACHE)/cache/download
python3 -I - "$root" "$work" <<'PY'
from pathlib import Path
import json,sys,zipfile
root,work=map(Path,sys.argv[1:]);version='v0.1.0'
for name in ['api','sdk']:
    module='github.com/luminyra/parley/'+name;src=root/name;dst=work/'proxy'/module/'@v';dst.mkdir(parents=True)
    (dst/(version+'.info')).write_text(json.dumps({'Version':version,'Time':'2026-01-01T00:00:00Z'}));(dst/(version+'.mod')).write_bytes((src/'go.mod').read_bytes());(dst/'list').write_text(version+'\n')
    with zipfile.ZipFile(dst/(version+'.zip'),'w') as z:
        for f in sorted(src.rglob('*')):
            if f.is_file():z.write(f,module+'@'+version+'/'+f.relative_to(src).as_posix())
PY
mkdir "$work/consumer"
cp test/sdk/testdata/consumer_test.go sdk/go.sum "$work/consumer/"
cd "$work/consumer"
go mod init example.invalid/customer >/dev/null
go mod edit -require=github.com/luminyra/parley/sdk@v0.1.0
export GOMODCACHE="$work/gomod" GOPROXY="file://$work/proxy,file://$cache" GOSUMDB=off GONOPROXY=none GOVCS="*:off"
go mod tidy
go list -tags parley_sdk_consumer -deps -test . >"$work/packages"
if grep -E 'github.com/(pion|livekit|jackc)/|github.com/luminyra/parley/internal/' "$work/packages"; then
  echo 'server or media dependency leaked into SDK' >&2
  exit 1
fi
pw=$(openssl rand -hex 24)
pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$pw" postgres:18-alpine)
pgaddr=$(docker port "$pg" 5432/tcp)
export PARLEY_DATABASE_URL="postgres://postgres:$pw@$pgaddr/postgres?sslmode=disable"
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -q -h 127.0.0.1 && break
  sleep .3
done
read -r PARLEY_LISTEN PARLEY_GRPC_LISTEN PARLEY_RTC_LISTEN PARLEY_RTC_ADMIN_LISTEN < <(python3 -I -c 'import socket;s=[socket.socket() for _ in range(4)];[p.bind(("127.0.0.1",0)) for p in s];print(*["127.0.0.1:%d"%p.getsockname()[1] for p in s])')
export PARLEY_LISTEN PARLEY_GRPC_LISTEN PARLEY_RTC_LISTEN PARLEY_RTC_ADMIN_LISTEN PARLEY_MEDIA=native
PARLEY_RTC_KEY=$(openssl rand -hex 32)
export PARLEY_RTC_KEY PARLEY_RTC_ADMIN_URL="http://$PARLEY_RTC_ADMIN_LISTEN" PARLEY_RTC_PUBLIC_URL="ws://$PARLEY_RTC_LISTEN/rtc/v1"
export PARLEY_GRPC_TLS_CERT="$work/cert.pem" PARLEY_GRPC_TLS_KEY="$work/key.pem"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost -addext 'subjectAltName=IP:127.0.0.1' -keyout "$PARLEY_GRPC_TLS_KEY" -out "$PARLEY_GRPC_TLS_CERT" >/dev/null 2>&1
"$work/parley" migrate
TEST_KEY_A=$("$work/parley" app-create a)
TEST_KEY_B=$("$work/parley" app-create b)
export TEST_KEY_A TEST_KEY_B
"$work/parley-rtc" &
node=$!
"$work/parley" serve &
control=$!
for _ in $(seq 1 50); do
  if curl -s --max-time 1 "http://$PARLEY_LISTEN/" >/dev/null && curl -s --max-time 1 "$PARLEY_RTC_ADMIN_URL/" >/dev/null; then break; fi
  sleep .1
done
go test -count=1 -timeout=30s -tags parley_sdk_consumer -v .
