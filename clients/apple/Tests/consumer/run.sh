#!/usr/bin/env bash
# 外部工程能不能只凭仓库地址和版本标签用上这两个包。全在临时目录里做，不动本仓库。
set -euo pipefail
root=$(cd "$(dirname "$0")/../../../.." && pwd)
work=$(cd "$(mktemp -d)" && pwd -P); trap 'rm -rf "$work"' EXIT
url=file://$work/parley.git

# 工作区快照 → 带标签的 git 仓库。
mkdir "$work/src"; cd "$root"
# 已跟踪但刚被删掉的文件要跳过，否则 rsync 报错。
git ls-files -co --exclude-standard -z | while IFS= read -r -d '' f; do
  if [[ -e $f || -L $f ]]; then printf '%s\0' "$f"; fi
done | rsync -a --from0 --files-from=- ./ "$work/src/"
cd "$work/src"
git init -q
git add -A
git -c user.name=test -c user.email=test@localhost -c commit.gpgsign=false commit -qm snapshot
git -c tag.gpgsign=false tag v0.1.0
git clone -q --bare . "$work/parley.git"

# 1. SwiftPM 工程。
mkdir -p "$work/app/Sources/App" "$work/app/Tests/AppTests"; cd "$work/app"
cat >Package.swift <<SWIFT
// swift-tools-version: 6.2
import PackageDescription
let package = Package(
    name: "App", platforms: [.iOS(.v18), .macCatalyst(.v18)],
    products: [.library(name: "App", targets: ["App"])],
    dependencies: [.package(url: "$url", from: "0.1.0")],
    targets: [
        .target(name: "App", dependencies: [.product(name: "ParleyVoice", package: "parley"),
                                            .product(name: "ParleyVoiceUI", package: "parley")]),
        .testTarget(name: "AppTests", dependencies: ["App"]),
    ])
SWIFT
cat >Sources/App/App.swift <<'SWIFT'
import ParleyVoice
import ParleyVoiceUI
import SwiftUI

@MainActor public func meeting(bearer: String) throws -> some View {
    let tickets = try TicketSource.endpoint(URL(string: "https://example.invalid/ticket")!, bearer: bearer)
    return VoiceMeetingView(call: VoiceCall(tickets: tickets), title: "会议", peerName: "对方") {}
}
SWIFT
cat >Tests/AppTests/AppTests.swift <<'SWIFT'
import App
import ParleyVoice
import SwiftUI
import Testing

@MainActor @Test func consumer() throws {
    #expect(throws: ApplicationKeyInClient()) { try meeting(bearer: "parley_sk_x") }
    // 画得出来，说明 WebRTC 已加载、资源包找得到（找不到会崩溃）。
    #expect(ImageRenderer(content: try meeting(bearer: "user").frame(width: 390, height: 844)).uiImage != nil)
    let found = (Bundle.allBundles + Bundle.allFrameworks).compactMap {
        $0.url(forResource: "ParleyVoice_ParleyVoiceUI", withExtension: "bundle").flatMap(Bundle.init(url:))
    }.first
    let words = try #require(found?.path(forResource: "en", ofType: "lproj").flatMap(Bundle.init(path:)))
    #expect(words.localizedString(forKey: "join", value: nil, table: nil) == "Join")
}
SWIFT
spm() {
  xcodebuild test -scheme App -destination 'platform=macOS,variant=Mac Catalyst' \
    -derivedDataPath "$work/dd-app" -packageCachePath "$work/cache-app" >"$work/app.log" 2>&1
}

# 2. Xcode 工程：Demo 改成远程引用。
mkdir "$work/xcode"; cp -R "$work/src/clients/apple/Demo" "$work/xcode/Demo"
rm -rf "$work/xcode/Demo/ParleyVoiceDemo.xcodeproj/project.xcworkspace"
python3 - "$work/xcode/Demo/ParleyVoiceDemo.xcodeproj/project.pbxproj" "$url" <<'PY'
import sys
path, url = sys.argv[1:]
text = open(path).read()
for old, new, count in [
    ('{isa = XCLocalSwiftPackageReference; relativePath = ..; }',
     '{isa = XCRemoteSwiftPackageReference; repositoryURL = "%s"; requirement = {kind = upToNextMajorVersion; minimumVersion = 0.1.0; }; }' % url, 1),
    ('{isa = XCSwiftPackageProductDependency; ', '{isa = XCSwiftPackageProductDependency; package = A00000000000000000000020; ', 2),
]:
    assert text.count(old) == count, old
    text = text.replace(old, new)
open(path, 'w').write(text)
PY
app() {
  xcodebuild build -project "$work/xcode/Demo/ParleyVoiceDemo.xcodeproj" -scheme ParleyVoiceDemo -destination 'generic/platform=iOS' \
    -derivedDataPath "$work/dd-xcode" -packageCachePath "$work/cache-xcode" CODE_SIGNING_ALLOWED=NO >"$work/xcode.log" 2>&1
}

status=0
spm & a=$!; app & b=$!
wait $a || status=1; wait $b || status=1
built=$work/dd-xcode/Build/Products/Debug-iphoneos/ParleyVoiceDemo.app
[[ -f $built/Frameworks/WebRTC.framework/WebRTC && -d $built/ParleyVoice_ParleyVoiceUI.bundle ]] || { echo 'App 里缺 WebRTC 或资源包'; status=1; }
grep -q '✔ Test consumer' "$work/app.log" || status=1
for log in app xcode; do
  # 解析到的必须是标签版本，不是本地目录。
  grep -qF "$work/parley.git @ 0.1.0" "$work/$log.log" || { echo "${log}：没有按标签解析"; status=1; }
  grep -E "@ 0\.1\.0|WebRTC: .*@|error:|✔ Test|✘|\*\* " "$work/$log.log" | grep -v CoreData | sort -u | sed "s/^/[$log] /"
done
exit $status
