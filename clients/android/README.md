# Parley 安卓双人语音

Kotlin + Jetpack Compose + 上游 libwebrtc（`io.github.webrtc-sdk:android`，BSD-3），走 `parley-rtc.v1`，不含 LiveKit 和 Flutter。协议和业务规则见 [`docs/native-audio.md`](../../docs/native-audio.md)，重连和终态的行为与 `internal/rtc/voice.js` 一致。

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
