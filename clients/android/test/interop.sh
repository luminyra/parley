#!/usr/bin/env bash
# 对着真的 Parley 和 parley-rtc 验证互通，只用合成音，不碰本机麦克风和扬声器。
#   test/interop.sh           两个 JVM 端
#   test/interop.sh android   再起一个临时的无窗口模拟器，访客是真实的会议界面
set -euo pipefail
cd "$(dirname "$0")/.."
android=$PWD parley=$(cd ../.. && pwd)
mode=${1:-jvm}
work=$(mktemp -d)
pids=()
pg=''
emulator=''
cleanup() {
  if [[ -n "$emulator" ]]; then
    "$adb" -s "$serial" emu kill >/dev/null 2>&1 || true
    for _ in $(seq 20); do kill -0 "$emulator" 2>/dev/null || break; sleep .5; done
    kill -9 "$emulator" 2>/dev/null || true
  fi
  [[ ${#pids[@]} -eq 0 ]] || kill "${pids[@]}" 2>/dev/null || true
  [[ -z "$pg" ]] || docker rm -fv "$pg" >/dev/null
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

if [[ $mode == android ]]; then
  adb=$ANDROID_HOME/platform-tools/adb
  console=5580 serial=emulator-5580
  image=system-images/android-36/google_apis/arm64-v8a
  [[ -d $ANDROID_HOME/$image ]] || { echo "没有系统镜像 $image，不自动下载" >&2; exit 2; }
  if lsof -nP -iTCP:$console -iTCP:$((console + 1)) -sTCP:LISTEN >/dev/null; then echo "端口 $console 已被占用" >&2; exit 2; fi
  export ANDROID_AVD_HOME=$work/avd
  mkdir -p "$ANDROID_AVD_HOME/parley.avd"
  printf 'avd.ini.encoding=UTF-8\npath=%s\ntarget=android-36\n' "$ANDROID_AVD_HOME/parley.avd" >"$ANDROID_AVD_HOME/parley.ini"
  cat >"$ANDROID_AVD_HOME/parley.avd/config.ini" <<INI
AvdId=parley
abi.type=arm64-v8a
hw.cpu.arch=arm64
hw.cpu.ncore=2
hw.ramSize=2048
hw.lcd.width=720
hw.lcd.height=1520
hw.lcd.density=320
hw.audioInput=yes
hw.audioOutput=yes
hw.camera.back=none
hw.camera.front=none
disk.dataPartition.size=2G
image.sysdir.1=$image/
tag.id=google_apis
INI
  # -no-audio：声音不进出宿主机。
  "$ANDROID_HOME/emulator/emulator" -avd parley -port $console -no-window -no-audio -no-boot-anim -no-snapshot \
    -cores 2 -memory 2048 -gpu swiftshader_indirect >"$work/emulator.log" 2>&1 &
  emulator=$!
fi

(
  cd "$parley"
  export GOWORK=off CGO_ENABLED=0
  go build -tags parley_native -o "$work/parley" ./cmd/parley
  go build -o "$work/parley-rtc" ./cmd/parley-rtc
)
password=$(openssl rand -hex 24)
pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$password" postgres:18-alpine)
for _ in $(seq 50); do docker exec "$pg" pg_isready -q -h 127.0.0.1 && break; sleep .3; done

api=$(port) rtc=$(port) admin=$(port)
PARLEY_DATABASE_URL="postgres://postgres:$password@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
export PARLEY_DATABASE_URL PARLEY_MEDIA=native
PARLEY_RTC_KEY=$(openssl rand -hex 32)
export PARLEY_RTC_KEY PARLEY_RTC_ADMIN_URL=http://127.0.0.1:$admin PARLEY_RTC_PUBLIC_URL=ws://127.0.0.1:$rtc/rtc/v1
export PARLEY_LISTEN=127.0.0.1:$api PARLEY_RTC_LISTEN=127.0.0.1:$rtc PARLEY_RTC_ADMIN_LISTEN=127.0.0.1:$admin
"$work/parley" migrate
PARLEY_TEST_KEY=$("$work/parley" app-create interop)
"$work/parley-rtc" & pids+=($!)
"$work/parley" serve & pids+=($!)
for p in "$rtc" "$api"; do for _ in $(seq 50); do nc -z 127.0.0.1 "$p" 2>/dev/null && break; sleep .1; done; done
export PARLEY_TEST_KEY PARLEY_TEST_API=http://127.0.0.1:$api

test='两个 JVM 端互通'
if [[ $mode == android ]]; then
  test='安卓端互通'
  gradle -q --console=plain :voice:assembleDebugAndroidTest
  for _ in $(seq 120); do
    kill -0 "$emulator" 2>/dev/null || { tail -20 "$work/emulator.log" >&2; exit 1; }
    [[ $("$adb" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r') == 1 ]] && break
    sleep 1
  done
  "$adb" -s "$serial" install -r -g voice/build/outputs/apk/androidTest/debug/voice-debug-androidTest.apk
  "$adb" -s "$serial" reverse "tcp:$rtc" "tcp:$rtc"
  export PARLEY_TEST_ADB=$adb PARLEY_TEST_SERIAL=$serial
fi
cd "$android"
gradle --console=plain :core:jvmTest --tests "*InteropTest.$test*"
