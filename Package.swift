// swift-tools-version: 6.2
import PackageDescription

/// 原生语音与受管多人会议。广播扩展可以单独链接 ParleyBroadcast。
///
/// 外部工程按仓库地址引用时，SwiftPM 只认根目录的清单。clients/apple/Package.swift 是指向这里的符号链接，
/// 本地包和 Demo 从那边进来，所以路径要看是从哪个目录读的。
let apple = Context.packageDirectory.hasSuffix("/clients/apple") ? "" : "clients/apple/"

let package = Package(
    name: "ParleyVoice",
    defaultLocalization: "zh-Hans",
    platforms: [.iOS(.v18), .macCatalyst(.v18)],
    products: [
        .library(name: "ParleyBroadcast", targets: ["ParleyBroadcast"]),
        .library(name: "ParleyVoice", targets: ["ParleyVoice"]),
        .library(name: "ParleyVoiceUI", targets: ["ParleyVoiceUI"]),
    ],
    dependencies: [
        // 上游 WebRTC 的预编译包（BSD），SwiftPM 按清单里的 SHA-256 校验。升级要重跑 clients/apple/Tests/live/run.sh。
        .package(url: "https://github.com/stasel/WebRTC.git", exact: "159.0.0"),
    ],
    targets: [
        .target(name: "ParleyBroadcast", path: apple + "Sources/ParleyBroadcast"),
        .target(name: "ParleyVoice", dependencies: ["ParleyBroadcast", .product(name: "WebRTC", package: "WebRTC")],
                path: apple + "Sources/ParleyVoice"),
        .target(name: "ParleyVoiceUI", dependencies: ["ParleyVoice"],
                path: apple + "Sources/ParleyVoiceUI", resources: [.process("Resources")]),
        .testTarget(name: "ParleyVoiceTests", dependencies: ["ParleyVoice", "ParleyVoiceUI"],
                    path: apple + "Tests/ParleyVoiceTests"),
    ],
    swiftLanguageModes: [.v6]
)
