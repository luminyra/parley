# Parley 原生会议 · iPhone / iPad

Swift 6 + SwiftUI，最低 iOS 18。媒体用上游 WebRTC 的预编译包（[stasel/WebRTC](https://github.com/stasel/WebRTC) 159.0.0，SwiftPM 校验 SHA-256）。受管多人会议使用 `parley-rtc.v2`，原有双人审批语音保留 `parley-rtc.v1`。

| 目录 | 内容 |
|---|---|
| `Sources/ParleyVoice` | 领票、信令、WebRTC 和设备管理。多人会议用 `MeetingCall`，双人审批语音用 `VoiceCall` |
| `Sources/ParleyVoiceUI` | 会议页 `VoiceMeetingView`，中、英、日文案 |
| `Demo` | 可安装的最小 App，也是接入示例 |
| `Tests` | 规则测试，以及对真实节点的通话测试 `Tests/live/run.sh` |

## 受管多人会议

宿主链接 `ParleyVoice`。在 Info.plist 写明 `NSMicrophoneUsageDescription` 和 `NSCameraUsageDescription`。业务后端验证当前用户、房间和成员权限，向 Parley 领取成员票，把 `protocol`、`url`、`token` 返回给 App。首次建连及每次重连都要取新票。应用密钥留在后端，客户端只使用用户登录凭证。线上使用 HTTPS / WSS。

```swift
import ParleyVoice
import WebRTC

// 在主线程创建并持有 call。进入房间、点设备按钮、离开分别触发相应操作。
let call = MeetingCall(tickets: try .endpoint(ticketEndpoint, bearer: userToken), ice: turnConfiguration)
call.onParticipants = { [weak call] members in
    guard let call else { return }
    for member in members where member.sid != call.connectionID {
        // 例：订阅所有人的声音。可见视频格子进入屏幕时再订阅其轨。
        for track in member.tracks where track.source == .microphone { call.subscribe(track.id) }
    }
}
call.onRemoteTrack = { trackID, track in
    // trackID 映射到 participants 中的 identity、sid 和 source。
    // 此处让宿主移除旧 renderer 后，用 video.add(view) 挂到对应的 RTCMTLVideoView。
    // track == nil 时解除绑定；音频由 WebRTC 播放。
    updateTile(trackID, track as? RTCVideoTrack)
}
call.onLocalTrack = { source, track in updateLocalPreview(source, track) }
call.onTrackError = { trackOrSource, reason in showTrackError(trackOrSource, reason) }
call.onEnded = { reason in showCallEnded(reason) }
try await call.connect()

// 以下各行分别绑定对应的按钮或页面事件。
try call.publish(.microphone)
try call.publish(.camera)
try call.publish(.screen)              // ReplayKit 在当前 App 内提示同意后开始采集
call.unpublish(.screen)
call.subscribe(selectedTrackID)
call.unsubscribe(selectedTrackID)
call.leave()
```

- `turnConfiguration` 是 `VoiceICE`，可传可信后端给的短期 TURN 凭据。默认无 ICE 服务器，跨 NAT、企业网及移动网络需自行配置 TURN。
- `connect()` 返回表示信令已入会，此时没有本地发布。成员目录是全量快照，远端轨以发布 ID 区分。SDK 去重并限制并发订阅，收到协商答复后交付媒体轨；首帧、实际声音和网络可达性仍须由宿主按需观察。
- 设置 `call.onSpeaking = { sids in … }` 后可知道谁在说话，当前值在 `call.speaking`。`sids` 是参会人的 `sid`，含自己，仅在变化时通知。不设置则不测量。
- 节点声明支持分层时，摄像头和共享屏幕使用 VP8 双层发布。高层为原尺寸，低层宽高减半，上限 100 kbit/s。两层使用相同的最大帧率。旧节点和麦克风保持单层。
- 双层视频默认从高层开始，SDK 每秒读取该轨的接收统计。连续两个窗口出现至少 8% 的丢包或停帧时，切到低层。摄像头已经播放过却不再解码，或完全收不到包，都计为停帧。静止的共享屏幕只在统计报告冻结时计为停帧。低层连续八窗健康解码后尝试回到高层。探高协商失败或高层再次受损时回低，下次需连续 16、最多 32 个健康窗再试。高层稳定八窗后恢复初始阈值。单层来源沿用原视频，不运行选层监控。
- 用 `call.subscribe(track.id, layer: .low)` 锁定一条轨，也可以指定高层。锁定期间不自动调整，调用 `call.subscribe(track.id, layer: nil)` 恢复自动。用 `call.preferredVideoLayer(track.id)` 查手动偏好，用 `call.receivingLayers` 查协商实际接收层。每次切层只重建本轨连接。以同一身份重连保留手动偏好，自动统计重新开始；取消订阅、原轨消失、身份变更和离会后清除选择。
- 信令在线时，暂时断开媒体连接有 8 秒恢复时间。远端轨连接失败、协商超时或节点繁忙时，会分别等待 0.5、1、2 秒重建订阅。连续连接满 10 秒后恢复三次重试额度。宿主应通过轨回调把视图绑定到新轨。取消订阅、轨从名单消失或会话结束后停止重试。额度耗尽后由 `onTrackError` 回报，宿主可先取消再显式订阅。
- 本地设备开启是异步操作。`publish` 立即校验会议状态，设备权限、协商或传输异常经 `onTrackError` 回报。本地发布偏好及遇到节点繁忙后是否再次发布由宿主决定。摄像头优先前置；屏幕只发布画面。一次性主持人静音会关闭当前麦克风发布，可由用户再次开启。
- 切到其他 App 后还要继续用摄像头，宿主需在 `UIBackgroundModes` 加 `audio` 和 `voip`，并按 Apple 的要求用视频通话画中画（`AVPictureInPictureVideoCallViewController`）留住画面。SDK 在系统支持时自动打开会话的多任务开关，`call.cameraWorksInBackground` 为 true 表示当前摄像头已打开该开关，不代表画中画已经显示。画中画被收起、别的 App 占用摄像头或设备过热时系统仍会中断采集，由 `call.onCameraInterrupted` 通知，结束后自动恢复。中断期间轨保持发布，是否撤销由宿主决定。后台持续采集尚未经真机验证。
- 页面销毁时调用 `leave()`；释放视频视图时对旧轨调用 `remove(view)`。断线、移出、被替换或结束时，SDK 停止采集、关闭每条 PeerConnection 和信令、撤销轨回调、交还音频会话。网络故障或音频中断后，由宿主决定何时再次 `connect()`。同一个 `MeetingCall` 以同一身份重新入会时，会从新快照恢复先前选中并且仍在发布的轨。断线期间可以 `unsubscribe(id)` 撤销选择，主动离会会清除选择。麦克风、摄像头与屏幕均需用户再次开启。媒体离线与业务主动退席分别处理。
- 需要跨 App 共享时，宿主和 Broadcast Upload Extension 配置同一个 App Group。用 `try call.publish(.screen, broadcast: MeetingBroadcastReceiver(appGroup: groupID))` 同步启动宿主接收器。仅在该调用成功返回后，让用户通过系统的 `RPSystemBroadcastPickerView` 选择自己的扩展。用户取消系统选择器且不再共享时，宿主调用 `unpublish(.screen)` 停止等待。签名、配置和接入步骤见[广播扩展说明](BROADCAST.md)。扩展链接 `ParleyBroadcast`，让自己的 `SampleHandler` 继承 `ParleyBroadcastSampleHandler`，并在扩展的 Info.plist 将 `ParleyAppGroup` 设为同一个 App Group ID。宿主需保持运行，停止广播、撤权、结束和主动离会均会拆除对应画面链路；系统挂起宿主时无法继续向 SFU 发布。没有扩展时使用应用内 ReplayKit 采集。两种模式都不采集屏幕音频，也不提供绕过系统授权的途径。

## 双人审批语音接入

节点和业务规则见 [双人语音说明](../../docs/native-audio.md)。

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

   首次发布的根标签为 `v0.1.0`。验证 SwiftPM 接入的步骤见[发布](#发布)。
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

## 原生媒体验收

在仓库根目录设置 `PARLEY_TEST_APPLE=1` 和 `PARLEY_TEST_CHROME`（Chromium 可执行路径）。运行 `GOWORK=off go test -v -count=1 -run '^TestMobileAdaptiveVideo$' ./test/native` 可复验自动选层。测试限制 Chromium 的 TURN 上行，先验证手动锁高，再恢复自动，核对低清与恢复高清的实际解码尺寸及独立麦克风连接。

iPhone 17 模拟器和 Mac Catalyst 已通过与 Chromium 的双向合成语音、接收浏览器摄像头画面测试。复验命令及首帧数据见[原生会议验收记录](../../docs/native-meetings.md)。使用相同环境执行 `GOWORK=off go test -v -count=1 -run TestMobilePublishesVideo ./test/native` 可复验 Catalyst 原生发布。测试向摄像头及共享屏幕发送器输入合成帧，由 Chromium 实际解码 640×360、320×180、640×360。以下项目仍待验证。

- 真实麦克风、听筒、扬声器、蓝牙耳机，以及回声消除效果
- 麦克风授权弹窗、来电打断和恢复、锁屏和后台通话、贴耳熄屏
- `DeviceAudio`（系统音频会话）整个文件：测试里用的是替身
- 会议页的触摸操作、旁白朗读、超大字号；只看过离屏渲染的静态画面，其中没有扬声器按钮
- Wi-Fi 和蜂窝切换、公网、企业网 TURN/TLS、WSS 证书、国内三网
- iPhone 真机与浏览器、Android 双向传送麦克风、摄像头和屏幕画面

双人审批语音的现成会议页仅覆盖语音。多人视频使用上文的 `MeetingCall`，需由宿主提供界面。当前没有集成 CallKit、来电推送或悬浮通话页。多人协议、跨 App 采集和终端互通尚未经真机验证。

## 真机手试

1. 在 `Demo/Local.xcconfig` 写 `DEVELOPMENT_TEAM = 你的团队`，用 Xcode 打开 `Demo/ParleyVoiceDemo.xcodeproj` 装到手机。
2. 按双人语音说明启动服务，监听地址和 `PARLEY_RTC_PUBLIC_URL` 换成手机能访问的局域网地址。Demo 只对本地网络放开明文连接，正式 App 要用 HTTPS 和 WSS。
3. 访客填邀请。主持人要填接入应用自己的领票地址，Demo 不接受应用密钥。

## 按可见成员订阅

使用手动订阅。成员列表或可见范围变化后，把完整成员列表、本人 identity、可见成员的 identity 集合和上次已应用的轨道 ID 集合传入 `MeetingSubscriptions`。始终保留远端音频和屏幕共享，只接收可见成员的摄像头。用 `subscribe(_:) 和 unsubscribe(_:)` 先执行 `unsubscribe`，再执行 `subscribe`。成功后保存 `desired`，切换会议或身份时清空。此方法只计算变化，不申请设备权限。
