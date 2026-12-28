#!/usr/bin/env bash
# 验证发布出去的包能用：发到临时目录，再从一个只认 Maven 坐标的外部工程（test/consumer）编译。
# 不碰 ~/.m2，不连任何要发布的远端；结束时删掉临时目录。
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$work/repo
version=$(sed -n 's/^version=//p' gradle.properties)
fail() { echo "失败：$*" >&2; exit 1; }

for module in core voice; do
  grep -oE "dev\.luminyra\.parley:$module:[0-9][^\"\`]*" README.md | sort -u | diff - <(echo "dev.luminyra.parley:$module:$version") >&2 \
    || fail "README 里 $module 的版本不是 $version"
done

gradle -q --console=plain "-Pparley.repo=$repo" publish
for file in core/$version/core-$version.module core-jvm/$version/core-jvm-$version.jar \
  core-android/$version/core-android-$version.aar voice/$version/voice-$version.aar voice/$version/voice-$version.pom; do
  [[ -f $repo/dev/luminyra/parley/$file ]] || fail "没有发布 $file"
done

# 复制出去再编译，免得沾到这里的工程和构建结果。
cp -R test/consumer "$work/consumer"
cd "$work/consumer"
gradle --console=plain "-Pparley.repo=$repo" "-Pparley.version=$version" \
  :core-only:assemble :core-only:jvmTest :voice-only:assembleRelease :app:assembleDebug :app:assembleRelease

# release 开了 R8：C++ 按名字找的类必须还在，四种 ABI 的库也要在。
apk=app/build/outputs/apk/release/app-release-unsigned.apk
unzip -q "$apk" 'classes*.dex' 'lib/*' -d "$work/apk"
for class in 'Lorg/webrtc/PeerConnection;' 'Lorg/webrtc/audio/WebRtcAudioRecord;'; do
  LC_ALL=C grep -qF "$class" "$work"/apk/classes*.dex || fail "R8 去掉了 $class"
done
for abi in arm64-v8a armeabi-v7a x86 x86_64; do
  [[ -f $work/apk/lib/$abi/libjingle_peerconnection_so.so ]] || fail "缺 $abi 的 WebRTC 库"
done
gradle -q --console=plain "-Pparley.repo=$repo" "-Pparley.version=$version" \
  :app:dependencies --configuration releaseRuntimeClasspath >"$work/deps"
grep -oE '(dev\.luminyra\.parley|io\.github\.webrtc-sdk|androidx\.compose\.runtime:runtime|io\.ktor:ktor-client-core):[^ ]+( -> [^ ]+)?' "$work/deps" | sort -u
if grep -qE 'project |FAILED|livekit' "$work/deps"; then fail '依赖里有不该有的东西'; fi
echo "通过：dev.luminyra.parley $version"
