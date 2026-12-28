// swift-tools-version: 6.2
import PackageDescription

/// Parley 原生双人语音。ParleyVoice 管取票、信令、媒体和音频会话；ParleyVoiceUI 是可直接嵌入的会议页。
let package = Package(
    name: "ParleyVoice",
    defaultLocalization: "zh-Hans",
    platforms: [.iOS(.v18), .macCatalyst(.v18)],
    products: [
        .library(name: "ParleyVoice", targets: ["ParleyVoice"]),
        .library(name: "ParleyVoiceUI", targets: ["ParleyVoiceUI"]),
    ],
    dependencies: [
        // 上游 WebRTC 的预编译包（BSD），SwiftPM 按清单里的 SHA-256 校验。升级要重跑 Tests/live/run.sh。
        .package(url: "https://github.com/stasel/WebRTC.git", exact: "159.0.0"),
    ],
    targets: [
        .target(name: "ParleyVoice", dependencies: [.product(name: "WebRTC", package: "WebRTC")]),
        .target(name: "ParleyVoiceUI", dependencies: ["ParleyVoice"], resources: [.process("Resources")]),
        .testTarget(name: "ParleyVoiceTests", dependencies: ["ParleyVoice", "ParleyVoiceUI"]),
    ],
    swiftLanguageModes: [.v6]
)
