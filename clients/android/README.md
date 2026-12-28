# Parley 安卓双人语音

Kotlin + Jetpack Compose + 上游 libwebrtc（`io.github.webrtc-sdk:android`，BSD-3），走 `parley-rtc.v1`，不含 LiveKit 和 Flutter。协议和业务规则见 [`docs/native-audio.md`](../../docs/native-audio.md)，重连和终态的行为与 `internal/rtc/voice.js` 一致。

| 模块 | 是什么 |
|---|---|
| `core` | Kotlin Multiplatform（目前编译安卓和 JVM）：领票、信令、通话状态机。媒体只留接口 `VoicePeer` |
| `voice` | 安卓库：WebRTC、音频设备、会议界面 `VoiceMeeting` |
| `app` | 手试用的壳，不是产品 |

工具版本和 AHA 相同：JDK 17、Gradle 9.7.1、`ANDROID_HOME` 里有 android-37.1。没有 `gradlew`。

## 接入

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

## 行为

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
```

互通测试发 440 Hz 和 880 Hz 合成音，在对端解码后认频率。安卓端把录到的内容换成合成音，在写入播放器前量收到的声音。不碰本机的麦克风和扬声器，结束时清掉自己起的进程、容器和模拟器。模拟器限 2 核 2 GB，用 5580 端口，需要已装好 `android-36/google_apis/arm64-v8a` 镜像，不会自动下载。

## 手试

按 `docs/native-audio.md` 起服务并放行一位访客，然后：

```sh
for p in 8080 7880; do adb -s <序列号> reverse tcp:$p tcp:$p; done
gradle :app:assembleDebug && adb -s <序列号> install -r app/build/outputs/apk/debug/app-debug.apk
```

在 App 里填访客 credential。`adb reverse` 只转发信令，语音走 UDP，设备要能直接连到节点给出的地址；真机一般要和电脑在同一局域网。

## 还没验证

真机的麦克风、扬声器、听筒和回声消除，蓝牙和有线耳机切换，来电打断，Android 9–15，TURN，移动网络。`app` 壳（debug 和 release）只编译过，没有在设备上启动；系统的授权弹窗也没有实际点过，互通测试安装时已直接授权。没有做后台通话、来电通知、主持人会控界面和 iOS 目标。
