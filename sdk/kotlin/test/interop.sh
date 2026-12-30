#!/usr/bin/env bash
# 对着真的 Parley 和 parley-rtc 验证互通，只用合成音，不碰本机麦克风和扬声器。
#   test/interop.sh           两个 JVM 端
#   test/interop.sh android   再起一个临时的无窗口模拟器，访客是真实的会议界面
#   test/interop.sh video     浏览器发合成相机画面，模拟器解码并上报首帧
set -euo pipefail
cd "$(dirname "$0")/.."
android=$PWD parley=$(cd ../.. && pwd)
mode=${1:-jvm}
case "$mode" in
  jvm|android|video) ;;
  *) echo "用法: $0 [jvm|android|video]" >&2; exit 2 ;;
esac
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

if [[ $mode == android || $mode == video ]]; then
  adb=$ANDROID_HOME/platform-tools/adb
  console=5580 serial=emulator-5580
  case "$(uname -m)" in
    arm64|aarch64) abi=arm64-v8a arch=arm64 ;;
    x86_64) abi=x86_64 arch=x86_64 ;;
    *) echo "不支持的模拟器架构 $(uname -m)" >&2; exit 2 ;;
  esac
  image=system-images/android-36/google_apis/$abi
  [[ -d $ANDROID_HOME/$image ]] || { echo "没有系统镜像 $image，不自动下载" >&2; exit 2; }
  python3 - "$console" <<'PY'
import socket, sys
for port in (int(sys.argv[1]), int(sys.argv[1]) + 1):
    with socket.socket() as sock:
        try:
            sock.bind(("127.0.0.1", port))
        except OSError as error:
            sys.exit(f"端口 {port} 不可用: {error}")
PY
  export ANDROID_AVD_HOME=$work/avd
  mkdir -p "$ANDROID_AVD_HOME/parley.avd"
  printf 'avd.ini.encoding=UTF-8\npath=%s\ntarget=android-36\n' "$ANDROID_AVD_HOME/parley.avd" >"$ANDROID_AVD_HOME/parley.ini"
  cat >"$ANDROID_AVD_HOME/parley.avd/config.ini" <<INI
AvdId=parley
abi.type=$abi
hw.cpu.arch=$arch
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

start_voice_backend() {
  (
    cd "$parley"
    export GOWORK=off CGO_ENABLED=0
    go build -o "$work/parley" ./cmd/parley
    go build -o "$work/parley-rtc" ./cmd/parley-rtc
  )
  password=$(openssl rand -hex 24)
  pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$password" postgres:18-alpine)
  for _ in $(seq 50); do docker exec "$pg" pg_isready -q -h 127.0.0.1 && break; sleep .3; done

  api=$(port) rtc=$(port) admin=$(port)
  PARLEY_DATABASE_URL="postgres://postgres:$password@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"
  export PARLEY_DATABASE_URL
  PARLEY_RTC_KEY=$(openssl rand -hex 32)
  export PARLEY_RTC_KEY PARLEY_RTC_ADMIN_URL=http://127.0.0.1:$admin PARLEY_RTC_PUBLIC_URL=ws://127.0.0.1:$rtc/rtc/v1
  export PARLEY_LISTEN=127.0.0.1:$api PARLEY_RTC_LISTEN=127.0.0.1:$rtc PARLEY_RTC_ADMIN_LISTEN=127.0.0.1:$admin
  "$work/parley" migrate
  PARLEY_TEST_KEY=$("$work/parley" app-create interop)
  "$work/parley-rtc" & pids+=($!)
  "$work/parley" serve & pids+=($!)
  for p in "$rtc" "$api"; do for _ in $(seq 50); do nc -z 127.0.0.1 "$p" 2>/dev/null && break; sleep .1; done; done
  export PARLEY_TEST_KEY PARLEY_TEST_API=http://127.0.0.1:$api
}

if [[ $mode != video ]]; then start_voice_backend; fi

test='两个 JVM 端互通'
if [[ $mode == android || $mode == video ]]; then
  test='安卓端互通'
  gradle -q --console=plain :voice:assembleDebugAndroidTest
  ready=false
  for _ in $(seq 300); do
    kill -0 "$emulator" 2>/dev/null || { tail -20 "$work/emulator.log" >&2; exit 1; }
    if [[ $("$adb" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r') == 1 ]] &&
       "$adb" -s "$serial" shell pm path android 2>/dev/null | rg -q '^package:'; then ready=true; break; fi
    sleep 1
  done
  [[ $ready == true ]] || { echo '模拟器未完成启动' >&2; exit 1; }
  "$adb" -s "$serial" shell input keyevent KEYCODE_WAKEUP
  "$adb" -s "$serial" shell wm dismiss-keyguard
  "$adb" -s "$serial" install -r -g voice/build/outputs/apk/androidTest/debug/voice-debug-androidTest.apk
  if [[ $mode == android ]]; then "$adb" -s "$serial" reverse "tcp:$rtc" "tcp:$rtc"; fi
  export PARLEY_TEST_ADB=$adb PARLEY_TEST_SERIAL=$serial
fi
if [[ $mode == video ]]; then
  cd "$parley"
  : "${PARLEY_TEST_CHROME:=$(command -v chromium || command -v google-chrome || printf '%s' '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')}"
  export PARLEY_TEST_CHROME
  [[ -x "$PARLEY_TEST_CHROME" ]] || { echo '找不到 Chromium' >&2; exit 2; }
  runs=${PARLEY_TEST_VIDEO_RUNS:-1}
  [[ $runs =~ ^[1-9][0-9]*$ ]] || { echo 'PARLEY_TEST_VIDEO_RUNS 须为正整数' >&2; exit 2; }
  "$adb" -s "$serial" shell setprop log.tag.ParleyFirstMedia DEBUG
  if [[ ${PARLEY_TEST_VIDEO_LAYERS:-0} == 1 ]]; then "$adb" -s "$serial" shell setprop log.tag.ParleyVideoLayers DEBUG; fi
  if [[ ${PARLEY_TEST_VIDEO_WEAK:-0} == 1 ]]; then
    [[ ${PARLEY_TEST_VIDEO_REJOIN:-0} == 0 ]] || { echo '弱网测试和信令重连测试请分开运行' >&2; exit 2; }
    "$adb" -s "$serial" shell setprop log.tag.ParleyWeakMedia DEBUG
  fi
  case ${PARLEY_TEST_VIDEO_REJOIN:-0} in
    0) ;;
    1|stop)
      "$adb" -s "$serial" shell setprop log.tag.ParleyRejoinTest DEBUG
      if [[ $PARLEY_TEST_VIDEO_REJOIN == stop ]]; then "$adb" -s "$serial" shell setprop log.tag.ParleyGapStopTest DEBUG; fi ;;
    *) echo 'PARLEY_TEST_VIDEO_REJOIN 须为 0、1 或 stop' >&2; exit 2 ;;
  esac
  suite='^TestMobileManagedVideo$'
  if [[ ${PARLEY_TEST_VIDEO_PUBLISH:-0} == 1 ]]; then suite='^TestMobilePublishesVideo$'; fi
  if [[ ${PARLEY_TEST_VIDEO_AUTO:-0} == 1 ]]; then suite='^TestMobileAdaptiveVideo$'; fi
  for ((i=1; i<=runs; i++)); do
    "$adb" -s "$serial" logcat -c
    status=0
    PARLEY_TEST_APPLE=0 GOWORK=off go test -v -count=1 -run "$suite" -timeout=180s ./test/native || status=$?
    "$adb" -s "$serial" logcat -d -s ParleyFirstMedia:D
    if ((status)); then exit "$status"; fi
  done
  exit
fi
cd "$android"
gradle --console=plain :core:jvmTest --rerun --tests "*InteropTest.$test*"
