# Parley 双人语音 · iPhone / iPad

Swift 6 + SwiftUI，最低 iOS 18。媒体用上游 WebRTC 的预编译包（[stasel/WebRTC](https://github.com/stasel/WebRTC) 159.0.0，SwiftPM 校验 SHA-256），信令是 `parley-rtc.v1`，不依赖 LiveKit。节点一侧的约定见 [双人语音说明](../../docs/native-audio.md)。

| 目录 | 内容 |
|---|---|
| `Sources/ParleyVoice` | 领票、信令、WebRTC、音频会话、重连。界面只看 `VoiceCall` |
| `Sources/ParleyVoiceUI` | 会议页 `VoiceMeetingView`，中、英、日文案 |
| `Demo` | 可安装的最小 App，也是接入示例 |
| `Tests` | 规则测试，以及对真实节点的通话测试 `Tests/live/run.sh` |

## 接入

1. 添加包，链接 `ParleyVoice` 和 `ParleyVoiceUI`。用哪种都行：
   - Xcode：File → Add Package Dependencies，填仓库地址，版本选 Up to Next Major。
   - `Package.swift`：

     ```swift
     // dependencies
     .package(url: "https://github.com/luminyra/parley.git", from: "0.1.0"),
     // target 的 dependencies
     .product(name: "ParleyVoice", package: "parley"),
     .product(name: "ParleyVoiceUI", package: "parley"),
     ```
   - 本地源码：添加本目录这个本地包。

   按地址引用要等仓库有了版本标签，见[发布](#发布)。
2. Info.plist 加 `NSMicrophoneUsageDescription`；要在锁屏或切到后台后继续通话，再给 `UIBackgroundModes` 加 `audio`。
3. 打开会议页：

```swift
import ParleyVoice
import ParleyVoiceUI

// 主持人或已登录成员：你自己的后端验证身份后，用应用密钥向 Parley 领票，把答复和状态码原样转回来。
let call = VoiceCall(tickets: try .endpoint(URL(string: "https://api.example.com/my-session/rtc-ticket")!, bearer: userToken))

// 免注册访客：邀请只能兑换一次。
let guest = try await ParleyGuest.redeem(at: parleyURL, invitation: invitation, displayName: "外部伙伴")
let call = VoiceCall(tickets: guest.tickets)

VoiceMeetingView(call: call, title: "项目评审", peerName: "林夏") { dismiss() }
```

- **应用密钥 `parley_sk_…` 只能留在业务后端。** 传给 `.endpoint`、`ParleyGuest(base:credential:)` 或 `ParleyGuest.redeem` 会抛 `ApplicationKeyInClient`：不发请求，不会让 App 崩溃，错误里也没有密钥。自己写的 `TicketSource { … }` 查不到，要自行保证。
- `call` 要存在 `@State` 或你自己的模型里，不要在 `body` 里新建。
- `VoiceMeetingView` 消失时会自动离开。自己写界面就要保证调用 `call.leave()`。
- `leave()` 只断开媒体。访客要归还席位，另调 `guest.leave()`，之后再进要重新放行。
- 换成自己的设计令牌：传 `VoiceTheme`。例如 AHA 可用 `VoiceTheme(background: AhaColor.bg, surface: AhaColor.side, accent: AhaColor.brand, onAccent: AhaColor.onBrand)`。
- 公网需要 TURN 时传 `VoiceCall(tickets:ice:)`，凭证由业务后端临时下发。Parley 目前还没有下发 TURN 凭证的接口。
- 音频会话由本包独占。通话期间，App 其他地方不要改 `AVAudioSession`。

## 行为

- 只有 ICE 和 DTLS 都通了才是 `connected`；只有最近一秒真的收到对方的包，`hearing` 才是 true。没有的话，界面写「已连接，还没收到对方的声音」。
- 等候放行时不激活音频会话。放行后自动连上，麦克风是关的，要本人打开。
- 个人或全场禁麦会关掉采集开关。解禁只是允许开麦，不会替本人打开。
- 断线后丢弃旧连接，重新领票，退避重试；每次故障最多 6 次、90 秒。来电占用声音时不断线。
- 被移出、会议结束、在别的设备入会、凭证失效都是终态，不重连。
- 离开和终态都会关闭 WebSocket、PeerConnection，停止采集，并交还音频会话。

## 测试

在本目录运行。都在 Mac 上以 Catalyst 执行，不开模拟器，不用麦克风，不出声。

```sh
# 规则测试，不需要后端
xcodebuild test -scheme ParleyVoice-Package -destination 'platform=macOS,variant=Mac Catalyst' -derivedDataPath DerivedData

# 真实通话：两个原生客户端 + parley + parley-rtc + 一次性 PostgreSQL + 本机 TURN。需要 Go 和 Docker
Tests/live/run.sh

# 编译 Demo
xcodebuild build -project Demo/ParleyVoiceDemo.xcodeproj -scheme ParleyVoiceDemo -destination 'generic/platform=iOS' -derivedDataPath DerivedData/demo CODE_SIGNING_ALLOWED=NO
```

真实通话测试把系统声音换成合成的 440 Hz 和 880 Hz，在对端解码后量频率。直连和强制 TURN 各走一遍：等候、放行、双向 Opus、禁麦后节点不转发、断信令换票、全场禁麦、另一台设备替换、移出、结束。

## 发布

清单只有一份，在仓库根目录；本目录的 `Package.swift` 是指向它的符号链接，两处不会不一致。版本就是仓库根上的标签，写成 `v0.1.0`：SwiftPM 认带 `v` 的标签，Go 模块也要求这样写。

打标签前先跑：

```sh
Tests/consumer/run.sh
```

它把当前工作区（含未提交的改动，不含被忽略的文件）复制成临时 git 仓库，打上 `v0.1.0`，再让两个空工程按 `file://` 地址和 `from: "0.1.0"` 引用：

1. SwiftPM 工程：用空的缓存解析，在 Catalyst 上编译并运行一个测试，核对公开接口和文案资源。
2. Xcode 工程：把 Demo 的本地包引用换成远程引用，编译真机架构，核对 App 里带上了 `WebRTC.framework` 和资源包。

不会改动本仓库，也不会推送。需要联网下载 WebRTC。

## 还没有验证

没有在真机或模拟器上运行过，下面这些**只写了代码或只通过了编译**：

- 真实麦克风、听筒、扬声器、蓝牙耳机，以及回声消除效果
- 麦克风授权弹窗、来电打断和恢复、锁屏和后台通话、贴耳熄屏
- `DeviceAudio`（系统音频会话）整个文件：测试里用的是替身
- 会议页的触摸操作、旁白朗读、超大字号；只看过离屏渲染的静态画面，其中没有扬声器按钮
- Wi-Fi 和蜂窝切换、公网、企业网 TURN/TLS、WSS 证书、国内三网
- 与浏览器端互通（协议相同，但没有一起测过）

没有做：CallKit 和来电推送、最小化后继续通话、视频、多人。

## 真机手试

1. 在 `Demo/Local.xcconfig` 写 `DEVELOPMENT_TEAM = 你的团队`，用 Xcode 打开 `Demo/ParleyVoiceDemo.xcodeproj` 装到手机。
2. 按双人语音说明启动服务，监听地址和 `PARLEY_RTC_PUBLIC_URL` 换成手机能访问的局域网地址。Demo 只对本地网络放开明文连接，正式 App 要用 HTTPS 和 WSS。
3. 访客填邀请。主持人要填接入应用自己的领票地址，Demo 不接受应用密钥。
