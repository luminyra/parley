# Parley Android SDK

Kotlin + Jetpack Compose + 上游 libwebrtc（`io.github.webrtc-sdk:android`，BSD-3）。双人审批语音走 `parley-rtc.v1`；受管多人会议走下文的原生 v2。双人协议和业务规则见 [`docs/native-audio.md`](../../docs/native-audio.md)，重连和终态的行为与 `internal/rtc/voice.js` 一致。

| 模块 | 是什么 |
|---|---|
| `core` | Kotlin Multiplatform（目前编译安卓和 JVM）：领票、信令、通话状态机。媒体只留接口 `VoicePeer` |
| `voice` | 安卓库：WebRTC、音频设备、会议界面 `VoiceMeeting` |
| `app` | 手试用的壳，不是产品 |

工具版本和 AHA 相同：JDK 17、Gradle 9.7.1、`ANDROID_HOME` 里有 android-37.1。没有 `gradlew`。

## 依赖坐标

| 坐标 | 给谁用 |
|---|---|
| `dev.luminyra.parley:voice:0.1.0` | 安卓 App，要现成的会议界面。带着 `core`、WebRTC 和 Compose 运行时 |
| `dev.luminyra.parley:core:0.1.0` | 自己画界面或自己接媒体。Gradle 自动选到 `core-android` 或 `core-jvm`，这两个不用直接写 |

```kotlin
implementation("dev.luminyra.parley:voice:0.1.0")
implementation("io.ktor:ktor-client-okhttp:3.6.3")   // HTTP 引擎自己选，这里不带
```

- **目前没有发到任何仓库**，要先按[发布](#发布)发到本机目录，再在 `settings.gradle.kts` 里加上那个目录。
- 要求 `minSdk` 28、`compileSdk` 37.1、JDK 17。接入验证用的是 Kotlin 2.5.0、AGP 9.5.3，更低的没有试过。
- `voice` 只发 release 变体，接入方的 debug 和 release 都用它。R8 规则随包带着，不用自己加。
- `core` 只有安卓和 JVM 目标，不能放进带 iOS 目标的 `commonMain`。

## 双人语音接入

```kotlin
val http = parleyHttp(OkHttp.create())          // 整个 App 一个
VoiceMeeting(
    meeting = sessionId,
    title = "周会",
    tickets = HttpTicketSource(http, "https://app.example/session/rtc-ticket", loginToken),
    signals = WebSocketSignals(http),
    onClose = { navigator.back() },
    peers = WebRtcPeers(context, iceServers),    // 需要 TURN 时才传
)
```

- 领票地址由业务后端实现：校验登录人，转发 Parley 的响应和状态码。访客也可直接用 `/v1/guest/ticket` 加访客 credential。**应用密钥只能在后端**，`parley_sk_` 开头的会被拒绝。
- 每次连接都重新领票，票不保存。明文 HTTP/WS 只允许连本机。
- `onClose` 只表示离开页面。要归还业务席位，另调 `/v1/guest/leave`。

## 双人语音行为

- 点「开麦加入」才申请麦克风权限；拒绝后仍能加入听。「静音加入」不申请权限。
- 关麦、被禁麦、没连上时，录音设备是放开的，不只是发静音。解禁后要本人再点开麦。
- 移出、结束、替换、身份失效后不重连。断网自动换票重连，保留原来的开关麦；连续失败 6 次后停下，可手动重新加入。
- 出声设备默认按蓝牙、有线耳机、听筒、扬声器的顺序，可以在界面上切换；插拔时重新选。来电等抢走音频焦点时关麦，之后不自动打开。
- 转屏不断线。退到后台会断开并说明，因为没有做前台服务。
- 「正在收到音频」只看有没有收到包。协议没有对方在场的通知，所以不显示对方是否在会。

## 验证

```sh
gradle :core:jvmTest :voice:testDebugUnitTest lintDebug :app:assembleDebug :app:assembleRelease
test/interop.sh            # 两个 JVM 端，对着真的 Parley 和 parley-rtc；要 Go 和 Docker
test/interop.sh android    # 访客换成临时模拟器里的真实会议界面
test/interop.sh video      # Chromium 发布 v2 摄像头，模拟器接收，核对渲染帧与节点首帧记录
PARLEY_TEST_VIDEO_RUNS=3 test/interop.sh video    # 同一临时模拟器，每轮重新启动 Chromium 和接收进程
PARLEY_TEST_VIDEO_REJOIN=1 test/interop.sh video  # 按需订阅，切断信令并重新入会，验证恢复解码与上报
PARLEY_TEST_VIDEO_REJOIN=stop test/interop.sh video  # 在断线期间取消自动订阅，重新入会后保持关闭
PARLEY_TEST_VIDEO_WEAK=1 test/interop.sh video  # 保持信令连接，首次 ICE 无可用路由，验证恢复画面、退避上限及取消
PARLEY_TEST_VIDEO_PUBLISH=1 test/interop.sh video # 模拟器发布合成摄像头和屏幕，Chromium 实际解码两种尺寸
PARLEY_TEST_VIDEO_LAYERS=1 test/interop.sh video  # 双层摄像头，以解码尺寸验证切换、重连保留与重选默认层
PARLEY_TEST_VIDEO_AUTO=1 test/interop.sh video    # TURN 上行受限时手动锁高、恢复自动、降层及恢复高清
```

互通测试发 440 Hz 和 880 Hz 合成音，在对端解码后认频率。安卓端把录到的内容换成合成音，在写入播放器前量收到的声音。不碰本机的麦克风和扬声器，结束时清掉自己起的进程、容器和模拟器。模拟器限 2 核 2 GB，用 5580 端口，按主机架构选择 Android 36 Google APIs 系统镜像。ARM64 需要 `arm64-v8a`，x86_64 需要 `x86_64`。请提前安装对应镜像并启用硬件加速，脚本不会自动下载。

视频测试同时输出 `ParleyFirstMedia` 调试日志，记录同一次订阅从创建到工厂可用、候选收集结束、应用应答、查询路径和上报的时间。节点的首帧时间截止于 SDK 收到首个有效解码帧，包含之前的排队和协商。帧到达后才查询 ICE 路径。模拟器冷启动与主机并发负载都会影响读数，此用例不能估算生产 P95。

## 发布

坐标和版本写在 `gradle.properties` 的 `group` 和 `version`，`core` 和 `voice` 一起升。发过的版本号不要重用。

```sh
gradle -Pparley.repo=/绝对路径/repo publish     # 只能发到本机目录，不给 parley.repo 就什么都不发
test/consumer.sh                                 # 发到临时目录，再从外部工程编译验证
```

```kotlin
// 接入方的 settings.gradle.kts
dependencyResolutionManagement.repositories {
    maven(File("/绝对路径/repo").toURI()) { content { includeGroup("dev.luminyra.parley") } }
}
```

`test/consumer.sh` 把 `test/consumer` 复制到临时目录，只用上面的坐标：单独依赖 `core`（公共代码、JVM、安卓，并在 JVM 上运行一遍）、单独依赖 `voice`、按 README 接入的 App（debug，以及开了 R8 的 release）。

真要发到外部仓库之前还缺：许可证（POM 里没有写）、签名、开发者信息和 javadoc 包，以及仓库地址和凭证。

## 手试

按 `docs/native-audio.md` 起服务并放行一位访客，然后：

```sh
for p in 8080 7880; do adb -s <序列号> reverse tcp:$p tcp:$p; done
gradle :app:assembleDebug && adb -s <序列号> install -r app/build/outputs/apk/debug/app-debug.apk
```

在 App 里填访客 credential。`adb reverse` 只转发信令，语音走 UDP，设备要能直接连到节点给出的地址；真机一般要和电脑在同一局域网。

## 还没验证

真机的麦克风、扬声器、听筒和回声消除，蓝牙和有线耳机切换，来电打断，Android 9–15，TURN，移动网络。`app` 壳（debug 和 release）只编译过，没有在设备上启动；系统的授权弹窗也没有实际点过，互通测试安装时已直接授权。没有做后台通话、来电通知、主持人会控界面和 iOS 目标。

## 原生多人会议（parley-rtc.v2）

业务后端验证当前登录人并代领受管成员票，客户端接收 protocol、url、token。SDK 每次入会调用一次领票函数，只接受 v2 票。不要把应用密钥、上游票或 SDP 写入日志。此处展示的是源码接口，尚未发布或经过真机互通验收。

```kotlin
val http = parleyHttp(OkHttp.create())
val tickets = HttpMeetingTicketSource(http, meetingTicketUrl) { currentAccessToken() }
val egl = EglBase.create()
val meeting = NativeMeeting(context, tickets::fetch, WebSocketSignals(http), iceServers, egl.eglBaseContext)
val session = lifecycleScope.launch { meeting.run() }
```

`meeting.state` 提供自己的 identity、SID、完整成员和已发布的轨。identity 有值后再调用发布接口。进入会议默认只收听，不会打开摄像头、屏幕或录音设备。若业务票位于嵌套 JSON，或者领票需要自定义请求体，可自行提供 `suspend () -> MeetingTicket` 并把响应中的协议、URL 和 token 传给 `MeetingTicket`。

取得 Android 运行时 `RECORD_AUDIO` 或 `CAMERA` 授权后，在协程中调用对应操作。摄像头和屏幕可同时发布，每种源同时只有一条。SDK 接管由工厂返回的采集器。

```kotlin
meeting.publish(MeetingSource.Microphone)
meeting.publish(MeetingSource.Camera, MeetingCapture {
    val cameras = Camera2Enumerator(context)
    val name = cameras.deviceNames.firstOrNull(cameras::isFrontFacing) ?: cameras.deviceNames.first()
    checkNotNull(cameras.createCapturer(name, null))
})
meeting.stopPublishing(MeetingSource.Microphone)
```

屏幕共享可直接使用 SDK 的 `shareScreen`。在可见 Activity 中通过系统授权界面取得当次同意。SDK 启动同进程的前台服务、显示可停止的通知，随后才创建投屏采集器。以下示例中的 `meeting` 是已加入的会议。

```kotlin
private val screenGrant = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
    val data = result.data
    if (result.resultCode == Activity.RESULT_OK && data != null) lifecycleScope.launch {
        try { meeting.shareScreen(result.resultCode, data) }
        catch (e: CancellationException) { throw e }
        catch (e: Exception) { showSharingError() } // 由宿主展示错误
    }
}

// 用户点击「共享屏幕」时调用，每次开始都重新征求同意。
val projection = checkNotNull(getSystemService(MediaProjectionManager::class.java))
screenGrant.launch(projection.createScreenCaptureIntent())
```

- 可用 `stopPublishing(MeetingSource.Screen)`、取消 `shareScreen` 的协程或点击通知「停止共享」结束。系统撤销投屏、断线、离会同样会回收采集与前台服务。通知本身不包含授权或票据。Android 13+ 未授予通知权限时，系统仍允许启动前台服务，宿主应始终在界面保留停止按钮。
- 控件重建时若希望继续当前共享，可由已持有会议的 ViewModel 管理共享协程。进程死亡或会话断开后不自动恢复投屏，须由用户重新加入并授权。前台服务仅用于共享屏幕画面，不采集设备声音，也不授予后台麦克风或摄像头权限。
- 服务声明和 `FOREGROUND_SERVICE`、`FOREGROUND_SERVICE_MEDIA_PROJECTION` 权限由库 manifest 合并，不需要宿主再声明。仅需普通语音、视频的宿主可用 manifest merger 的 `tools:node="remove"` 移除 `dev.luminyra.parley.voice.ProjectionService` 及未使用的投屏权限。已有自有投屏服务仍可通过 `publish(MeetingSource.Screen, MeetingCapture { … })` 对接；使用自有采集器时由宿主处理授权和系统停止回调。

- 根据 `state.participants` 渲染成员和来源，远端音轨自动播放。对视频轨先用共享 EGL 初始化 `SurfaceViewRenderer`，然后调用 `meeting.setVideoSink(track.id, renderer)`。本地预览用 `setLocalVideoSink(MeetingSource.Camera, renderer)`。销毁视图前先传 `null` 解绑，再调用 `renderer.release()`。
- 人多时可将 `autoSubscribe` 设为 `false`，按需 `subscribe(track.id)`，也可 `subscribe(track.id, false)` 停止某个订阅。`state.speaking` 是正在说话的人的 sid，含自己，仅在有人收集 `state` 时测量。`state.receiving` 和 `state.publishing` 表示已完成 SDP 协商，不能据此判断一定收到了媒体包。
- 新节点声明支持分层时，横屏或竖屏采集尺寸达到 480×270 的摄像头和共享屏幕发布原尺寸高层和宽高减半的低层。低层最高 320 kbit/s，两层使用相同的最大帧率，由内置的 VP8 编码器编码，不用手机的硬件编码器。小图、音频及旧节点仍使用单层发布。
- 双层视频默认从高层开始，SDK 每秒读取该轨的接收统计。连续两个窗口出现至少 8% 的丢包或停帧时，切到低层。摄像头已经播放过却不再解码，或完全收不到包，都计为停帧。静止的共享屏幕只在统计报告冻结时计为停帧。低层连续八窗健康解码后尝试回到高层。探高协商失败或高层再次受损时回低，下次需连续 16、最多 32 个健康窗再试。高层稳定八窗后恢复初始阈值。单层来源沿用原视频，不运行选层监控。
- 用 `meeting.subscribe(track.id, MeetingVideoLayer.Low)` 锁定一条轨，也可以指定高层。锁定期间不自动调整，调用 `meeting.subscribe(track.id, null)` 恢复自动。用 `meeting.preferredVideoLayer(track.id)` 查手动偏好，用 `meeting.state.value.receivingLayers` 查协商实际接收层。每次切层只重建本轨连接。以同一身份重连保留手动偏好，自动统计重新开始；取消订阅、原轨消失、身份变更和离会后清除选择。
- 信令在线时，暂时断开媒体连接有 8 秒恢复时间。远端轨连接失败或节点返回连接超时时，会分别等待 0.5、1、2 秒重建订阅。连续连接满 10 秒后恢复三次重试额度，重建后沿用已绑定的渲染目标。协商时遇到节点繁忙可复用尚未收到答复的 offer，最多尝试五次。取消订阅、轨从名单消失或会话结束后停止重试。额度耗尽后会报告媒体错误，宿主可先取消再显式订阅。
- 节点一次性静音会关闭本地麦克风并释放录音设备。来电抢占音频焦点时也会关麦。自有采集器遇到系统终止事件时，宿主应调用相应的 `stopPublishing`。宿主应处理权限拒绝、发布异常和 `state.mediaError`。使用 `audioRoutes` 观察输出设备，以 `selectRoute` 切换。
- `session.cancelAndJoin()` 断开信令并停止所有采集。释放所有 renderer 后再 `egl.release()`，应用持有的共享 HTTP 客户端按自身生命周期关闭。离开业务会议、踢人或结束会议仍由业务后端处理。
- `run()` 返回 `End.Disconnected` 时，宿主可在同一个 `NativeMeeting` 上再次调用 `run()`。如果此时已决定离会，宿主应丢弃该实例；下一场会议创建新的实例。重连时 SDK 重新领票，身份一致时恢复仍在场轨的手动订阅和取消订阅。在重连间隙可以对上次名单中的远端轨调用 `subscribe(track.id, false)`，阻止下次恢复。结束会话、取消运行、身份变更或原轨消失时清除相应选择。麦克风、摄像头和屏幕都需用户重新开启。被移出、被顶替、会议关闭或身份失效时应停止重连。没有后台通话服务的 App 应在切入后台时断开。

## 按可见成员订阅

入会时设置 `autoSubscribe = false`。成员列表或可见范围变化后，把完整成员列表、本人 identity、可见成员的 identity 集合和上次已应用的轨道 ID 集合传入 `planMeetingSubscriptions`。始终保留远端音频和屏幕共享，只接收可见成员的摄像头。用 `subscribe(trackId, enabled)` 先执行 `unsubscribe`，再执行 `subscribe`。成功后保存 `desired`，切换会议或身份时清空。此方法只计算变化，不申请设备权限。
