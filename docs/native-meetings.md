# Parley 原生多人会议

已有账号系统的应用可以使用原生节点开受管会议。Parley 控制面负责席位、成员授权和会控，`parley-rtc` 通过 WebRTC 转发同一房间内的 RTP。媒体不经过业务后端。受管和访客协议由同一个节点提供。

| 房型 | 原生协议 | 允许发布 |
| --- | --- | --- |
| 显式 `mediaKind: audio` 的受管会议 | `parley-rtc.v2` | 一路麦克风，Opus |
| 显式 `mediaKind: video` 的受管会议 | `parley-rtc.v2` | 每位成员可各发一路麦克风、摄像头和屏幕画面。两个视频源可同时发布 VP8，支持单层和高低两层 |
| 省略 `mediaKind` 的原生访客会议 | `parley-rtc.v1` | [双人语音、邀请和审批](native-audio.md) |

## 连接一场受管会议

1. 可信后端检查本应用的登录身份和建房权限，以应用密钥调用 `POST /v1/backend/meetings`。例如请求体为 `{"requestId":"room-42","ownerId":"user-1","title":"评审","capacity":12,"mediaKind":"video"}`。保存返回的 `sessionId` 和实例地址。容量为 1–100，含主持人席位，且不超过[应用的上限](../README.md#房间上限)。
2. 每次加入或重连，业务后端重新检查成员资格，调用 `POST /v1/backend/sessions/{sid}/member-ticket`，传已核实的 `userId` 和可选 `displayName`。将返回的个人票交给对应客户端。原生票的 `protocol` 为 `parley-rtc.v2`，45 秒内可用一次。不要将票放入 URL、日志或广播扩展，也不要将应用密钥交给终端。
3. 客户端在票中指定的 `/rtc/v2` 建立 WebSocket，首条消息为 `{"type":"join","token":"…"}`。收到 `joined` 后，`state` 快照给出每位成员的业务身份、连接 ID 和轨道。即使没有开麦、开摄像头也能在场。收到 `joined` 或 SDP 应答只证明对应信令阶段完成，不能据此显示已收到声音或画面。
4. 发布以 `publish` 指定 `microphone`、`camera` 或 `screen`。订阅以 `subscribe` 指定快照里的轨道 ID。两者均发送单向、已收集 ICE 候选的 SDP offer，节点以操作 ID 回 `answer` 或 `error`。停止某条收发连接使用 `drop`。客户端应用优先使用下表 SDK。大房间应根据需要订阅，页面不可见的摄像头可停止接收。
5. 业务静音只停止当前的麦克风发布，保留摄像头和屏幕，成员之后可自行开麦。在场、主动离开、移出、重复入会和结束使用[受管会议 HTTP 契约](managed-meetings.md)。同一身份的新连接会替换旧连接。信令短暂中断时可以[恢复原连接](#信令中断后的恢复)，恢复不了再用新票入会，此时终端不要自行恢复屏幕采集。

| 客户端 | 接入入口与屏幕来源 |
| --- | --- |
| [Web / Electron](../sdk/react/README.md) | React `MeetingCall` 或 `joinMeeting`，也可直接使用节点的 `/meeting.js` 与 `/meeting`。浏览器使用系统分享选择器，Electron 由主进程处理来源选择。 |
| [iPhone / iPad](../sdk/swift/README.md) | `MeetingCall`、WebRTC 视频轨和 ReplayKit。可采集应用内画面；跨应用共享需要宿主嵌入 [Broadcast Upload Extension](../sdk/swift/BROADCAST.md) 并配置 App Group。 |
| [Android](../sdk/kotlin/README.md) | `NativeMeeting` 支持按源发布和绑定视频 renderer。取得当次系统授权后调用 `shareScreen(resultCode, data)`。SDK 启动带通知的 MediaProjection 前台服务并采集屏幕画面。 |

## 谁在说话

三端 SDK 都按成员的 `sid` 给出正在说话的人，含自己。

| 客户端 | 接口 |
| --- | --- |
| Web / Electron | `joinMeeting` 的 `onSpeaking(sids)` |
| iPhone / iPad | `MeetingCall.onSpeaking` 和 `MeetingCall.speaking` |
| Android | `NativeMeetingState.speaking` |

- 依据是各条麦克风连接的 WebRTC 统计中的 `audioLevel`，超过 0.02 算说话。SDK 不另外处理声音，节点和协议没有变化。
- 每 250 毫秒读一次。同时收发的麦克风超过 10 路时放慢，每路多 25 毫秒。停顿约 0.7 秒才算说完。只在名单变化时通知。
- 关麦、取消订阅、媒体连接中断、断线和离会时立即移除。没有订阅的麦克风无从得知。
- Web 不传 `onSpeaking`、Apple 不设置 `onSpeaking`、Android 没有人收集 `state` 时不测量。浏览器不提供 `audioLevel` 时，名单始终为空。

## 信令中断后的恢复

信令 WebSocket 断开不代表媒体断开。支持恢复的客户端在 `join` 中带 `resumable: true`，节点在 `joined` 中返回恢复凭证 `resume` 和有效时长 `resumeMs`（20 秒）。连接异常中断后，节点在这段时间内保留该成员的席位、名单条目和媒体连接，正在传输的声音和画面不受影响。

客户端在同一地址新建 WebSocket，首条消息为 `{"type":"resume","token":"…","pipes":["…"]}`，`pipes` 列出它仍持有的发布和订阅 ID。节点回复 `resumed`，其中的 `pipes` 是双方都有的 ID，随后重发成员快照。任何一方独有的连接都会关闭。没有等到应答的 offer 由客户端用原 ID 重发。

- 恢复凭证只在内存中，与席位同时失效，不能用来入会，也不要写入日志。移出、结束、改派、同一身份重新入会或超时后，节点回复 `{"type":"leave","reason":"expired"}`，客户端改为领取新票。
- 主动离开不保留席位：发送 `leave`，或用关闭帧关闭连接。客户端放弃一个无响应的信令连接但仍要继续通话时，用关闭码 4000。
- 断线期间成员仍显示在场并占用席位，最长 20 秒。媒体路径本身也中断时，各条媒体连接按原有方式重建。
- 目前由 Web SDK 实现。Apple 和 Android SDK 不发送 `resumable`，断线后仍用新票重新入会。旧客户端和旧节点之间的行为不变。

## 分层视频

v2 节点在入会确认的 `videoLayers` 字段声明支持分层。发布者在同一条视频连接发送 VP8 的 low、high 两个 RID，节点按实际收到的数据在成员快照中公布可选层。每位接收者可分别选择摄像头和屏幕的清晰度。Web SDK 与节点都支持连接复用时，切层保留该用户原有的订阅、远端轨道和播放器。节点在等待目标层完整的 VP8 关键帧时继续转发原层，写出目标关键帧后才确认。其他媒体连接保持不变。麦克风和单层视频沿用原有订阅方式。

仅低清先到时，新订阅可以先收低清，订阅应答的 `layer` 字段标明实际层。高清随后可用时，支持分层的客户端可切到高清。旧客户端可以继续解码原来的低清流。

节点通过 `joined.layerSwitch` 声明复用能力。Web 客户端在 `subscribe` 中请求 `layerSwitch: true`，并等待该订阅的 `answer.layerSwitch` 确认。之后可以发送 `set-layer`，携带订阅操作 `id`、目标 `layer` 和递增的非零 `request`。节点用相同序号回复 `layer-changed` 或 `layer-rejected`，回执不代表终端已经解码。未协商复用、节点拒绝或客户端 5 秒内没有收到匹配回执时，Web SDK 重建该轨订阅。当前 Apple 和 Android SDK 继续使用重订阅。

接收端默认自动选择清晰度。它按轨道观察丢包和解码进展，持续受损时转到低清，低清稳定后再尝试高清。手选高清或低清会锁定该轨道，改回自动即可重新启用自适应。摄像头和屏幕共享可以分别设置。

Deck 的订阅明细显示节点为该订阅选择的层。单层轨不显示清晰度标签。高清与低清的实际分辨率取决于采集尺寸。上行带宽不足时，发布端编码器可能暂停高清，即使接收者锁定了高清也无法强制发布端产生高清帧。

## 排查听不到声音或看不到画面

在 Deck 的「音视频与会议」打开相应场次，先确认发布者与接收者的业务身份，再逐项检查。

1. 查看发布者有没有对应的麦克风、摄像头或屏幕轨。缺少某一路时，检查该来源的采集授权、静音状态和系统是否已停止共享。
2. 在接收者的订阅中找到同一发布者和来源。没有订阅时检查客户端的订阅选择；已有订阅但媒体连接未建立时检查 ICE 和 TURN 可达性。
3. Web、Apple 和 Android SDK 在订阅开始后 30 秒内查找首个非丢包补偿音频样本或首个已解码视频帧。Android 接收视频时以解码器交付有效尺寸的帧为准，随后查询一次 ICE 路径；音频仍从接收统计中扣除补偿样本。Deck 显示接收端首次观测到媒体的耗时和当时的 ICE 路径。「直连」指终端到 RTC 节点没有经过 TURN。若已收到媒体但无法识别路径，会显示路径未知。旧客户端、缺少必要的接收统计或观测超窗，都可能没有首媒体记录。
4. 有首媒体记录仍听不到或看不到时，检查浏览器播放权限、音量、蓝牙输出和视频元素绑定。首媒体记录只证明这条订阅曾收到媒体，不能判断当前是否卡顿、扬声器是否发声或屏幕是否显示。

Web 演示页的入会耗时从调用 `joinMeeting` 到收到入会确认，外部提前领票的时间不计入。浏览器测试中的 `cutToMediaMs` 从主动切断信令开始，覆盖重新领票、入会、订阅和重新收到各轨的全过程。

| 验证环境 | 复验入口或验收条件 |
| --- | --- |
| Web 双端，直连与本机 TURN | 运行 `bash test/native/run.sh`。两端须入会，受管会议的接收方须实际收到三轨、断线后重新收到三轨，停止屏幕源后仍收到相机和麦克风。 |
| 两个 Mac Catalyst 客户端 | 运行 `bash sdk/swift/Tests/live/run.sh`。双人语音 v1 使用合成音源，两端必须解码出对方的频率。 |
| Chromium 与 Apple SDK | 运行下方的 Apple 互通测试。v1 双向鉴频，v2 由浏览器发布摄像头，Apple 接收端须交付有效视频帧且节点能查到该订阅的首帧记录。 |
| Android 测试端 | 运行 `bash sdk/kotlin/test/interop.sh android`。模拟器与 JVM 主持人的双人语音 v1 须通过鉴频、会控和重连。 |
| Chromium 与 Android 模拟器 | 运行 `bash sdk/kotlin/test/interop.sh video`。浏览器发布 v2 摄像头，Android 须向渲染器交付有效视频帧，节点须收到该轨的首帧记录。 |
| Web、iPhone 与 Android 真机 | 三种组合分别双向通话，记录尝试次数、入会成功次数、首音与首帧时间。在 Wi-Fi 与蜂窝切换、企业网只能经 TURN、蓝牙切换和系统停止共享时分别记录路径、恢复时间和仍在传输的媒体源。需要设备与对应网络单独验收。 |

Apple 互通测试从 Parley 根目录运行。默认使用 Mac Catalyst。若要验证 iOS 模拟器，先导出 `PARLEY_TEST_IOS_SIMULATOR` 为已启动模拟器的 UDID。

```sh
export PARLEY_TEST_CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
PARLEY_TEST_APPLE=1 GOWORK=off go test -count=1 -v -run 'Test(AppleBrowserAudio|MobileManagedVideo)$' -timeout=5m ./test/native
```

### 第一阶段实测记录（2026-12-28）

客户端重连、RTC 转发、Deck 大房间及用户历史查询的优化与复现命令见[性能与验收记录](performance.md)。

| 场景 | 入会成功 / 尝试 | 首音 / 摄像头首帧 / 屏幕首帧 | 切断信令到重新收到对应三轨 |
| --- | --- | --- | --- |
| Chromium 双端直连 | 2/2 | 325 / 346 / 334 ms | 769 / 768 / 769 ms |
| Chromium 双端经本机 TURN | 2/2 | 349 / 349 / 347 ms | 755 / 755 / 755 ms |

跨端直连时，Chromium 发布合成摄像头，Mac Catalyst、iPhone 17 模拟器和 Android 模拟器均在断开后重新入会并恢复先前选中的远端轨。从恢复订阅到接收端首帧分别为 529 ms、523 ms 和 1,058 ms。三组均验证了渲染器收到画面和节点收到上报。它们是本机单次观测，未测生产延迟分布。

本轮尚未完成第一阶段真机验收。需要 Web ↔ iPhone、Web ↔ Android、iPhone ↔ Android 双向实测，记录各自的音频输出、摄像头和屏幕接收情况。Wi-Fi 与蜂窝切换、企业网经 TURN、蓝牙设备切换、系统停止投屏后其他媒体继续传输，都需在相应设备与网络上复验。第二阶段的本机弱网与分层数据见[性能验收记录](performance.md)。第三阶段百人长测与多节点恢复尚待验收。

## 独立部署和网络

沿用[独立原生服务启动说明](native-audio.md#用麦克风手试)准备专用数据库和应用密钥。对已有部署应先排空在途场次并升级客户端。当前节点将票、连接和路由保存在内存中。控制面管理请求和终端信令须落到同一 RTC 节点；节点重启后需要重新领票、入会和发布。

Parley 默认使用 `PARLEY_RTC_ADMIN_URL` 指定的单个 RTC 管理地址。需要多个 RTC 节点时可设置 `PARLEY_RTC_NODES`，格式为逗号分隔的 `alias=http(s)://host`，例如 `east=http://10.0.0.11:7881,west=http://10.0.0.12:7881`。新建会话会从未排空的节点中选择剩余席位最多的一个，并把节点别名写入会话记录。把条目写成 `-east=...` 可以排空该节点，已有会话仍可继续访问，新的会话不会分配到它。单次请求失败不会切换节点。

每个房间按 `capacity` 全额预留节点席位，避免入会时才发现节点已满。所有节点都放不下时，建房返回 `503 PARLEY_NO_CAPACITY`。一个节点默认 128 席，因此容纳一场 100 席的会议后只剩 28 席可供预留。多数房间坐不满时，可用 `PARLEY_RTC_NODE_CAPACITY` 调高每个节点可预留的席位数，代价是同时坐满时后来者可能无法入会。0.3.0 及更早的节点不上报容量，未设置该项时不受限制。

### 节点失联与改派

控制面每 5 秒检查一次各节点。节点连续失联达到 `PARLEY_RTC_LOST_AFTER`（默认 30 秒）且另有健康节点能容纳时，未结束的场次改派到该节点，媒体纪元 `media_epoch` 递增。客户端按断线处理，重新取票后进入新节点。旧节点恢复后，控制面命令它断开旧纪元的连接并作废旧票，确认之前不会把同一场次再分配给它。只有一个节点，或其他节点都放不下时，场次留在原节点等待恢复。

控制面与节点之间的网络中断也会触发改派，即使终端当时仍能连到旧节点。设为 `0` 可以关闭改派。升级时先更新 RTC 节点，再更新控制面。0.3.0 及更早的节点不识别纪元，清理旧房间时会向残留的客户端报告会议结束。

### 更新节点

设置 `PARLEY_RTC_DRAIN_WAIT` 后，节点收到 SIGTERM 时先进入排空状态，直到没有在用的房间或等待超时，再断开剩余连接并退出。排空期间：

- 不接收新房间。已有人在场的房间照常通话，成员仍可加入和重连。
- 管理口的 `POST /v1/status` 返回 `{"rooms":…,"peers":…,"capacity":…,"draining":true}`，`rooms` 为在用的房间数。节点日志记录开始、结束和超时剩余的数量。
- 控制面把新房间分到其他节点，并把该节点上无人使用的场次改派出去。节点停止后，仍留在上面的场次随即改派，不再等 `PARLEY_RTC_LOST_AFTER`。该值为 `0`，或没有其他节点能容纳时，场次留在原节点。

部署工具的停止超时须长于等待时间，例如 systemd 的 `TimeoutStopSec`。再次发送信号会立即终止进程。只有一个节点时，排空期间无法开始新的通话，可保持默认值。

### 设置

| 设置 | 用途 |
| --- | --- |
| `PARLEY_DATABASE_URL` | 控制面使用的 PostgreSQL 连接地址 |
| `PARLEY_RTC_ADMIN_URL=http://127.0.0.1:7881`、`PARLEY_RTC_ADMIN_LISTEN` | 分别由控制面和 RTC 节点使用。管理口只开放给可信服务，跨主机应使用私网和 TLS。明文 HTTP 只能连接回环、私网、链路本地和 `100.64.0.0/10` 地址，域名按实际连接的 IP 判断，且不经过 `HTTP_PROXY`。公网地址须使用 HTTPS |
| `PARLEY_RTC_NODES` | 可选的 RTC 节点列表，使用 `alias=http(s)://host`，以逗号分隔。前缀 `-` 表示排空该节点。别名只用于会话路由和 Deck 展示，不向客户端暴露管理地址 |
| `PARLEY_RTC_DRAIN_WAIT` | RTC 节点使用。收到停止信号后等待在用房间结束的最长时间，例如 `30m`。默认 `0s`，立即停止 |
| `PARLEY_RTC_NODE_KEYS` | 控制面使用。可选的单节点密钥，格式为 `alias=密钥`，以逗号分隔，每个至少 32 字节。对应节点把自己的 `PARLEY_RTC_KEY` 设为该值。未列出的节点继续使用共用密钥 |
| `PARLEY_RTC_ALLOW_PUBLIC_HTTP` | 控制面使用。设为 `true` 时允许以明文 HTTP 连接公网地址，管理密钥和票会以明文传输。默认 `false` |
| `PARLEY_RTC_LOST_AFTER` | 控制面使用。节点失联多久后改派其场次，默认 `30s`，`0` 表示从不改派 |
| `PARLEY_RTC_NODE_CAPACITY` | 控制面使用。每个节点可预留的席位数，默认 `0`，采用节点上报的值 |
| `PARLEY_RTC_TRUSTED_PROXIES` | RTC 节点使用。逗号分隔的反向代理 CIDR，例如 `127.0.0.1/32,10.0.0.0/8`。只有来自这些地址的请求才采信转发头中的客户端 IP。未设置时，经过代理的连接都显示为代理的地址 |
| `PARLEY_RTC_KEY` | 两服务共用的管理密钥，至少 32 字节，独立于业务应用密钥。可用 `PARLEY_RTC_NODE_KEYS` 为节点单独设置 |
| `PARLEY_RTC_PUBLIC_URL=wss://rtc.example.com/rtc/v2`、`PARLEY_RTC_LISTEN` | 节点使用同一公开主机生成 `/rtc/v1`、`/rtc/v2` 两种票地址。公开监听默认 `127.0.0.1:7880`，在反代启用 WebSocket 转发 |
| `PARLEY_RTC_BROWSER_ORIGINS` | 默认仅允许与公开信令同源的网页。其他受信网页逐项列出完整 HTTPS Origin，以逗号分隔，不带路径、尾斜线或通配符。本机开发允许回环 HTTP。该名单只控制浏览器来源，入会始终需要个人票 |
| `PARLEY_RTC_SPEECH_URL`、`PARLEY_RTC_SPEECH_KEY` | RTC 节点使用。应用接收[会上语音](managed-meetings.md#取音频)的地址和密钥，一起设置。密钥至少 32 字节。地址须为 HTTPS，回环地址可用 HTTP，不带查询参数。都不设置时不支持取音频。会改派场次的各节点应设为相同的值 |
| `PARLEY_RTC_UDP_PORT` | 可选单端口模式。设为 `443` 时所有房间和连接共用 UDP 443，必须移除 `PARLEY_RTC_UDP_MIN` 和 `PARLEY_RTC_UDP_MAX`。有 1:1 NAT 时将 `PARLEY_RTC_ADVERTISE_IP` 指向公网 IP，保持内外端口一致。不要在同一地址上另启 HTTP/3。Linux 低端口可能需要 `CAP_NET_BIND_SERVICE` |
| `PARLEY_RTC_ADVERTISE_IP`、`PARLEY_RTC_UDP_MIN`、`PARLEY_RTC_UDP_MAX` | 对端口保持的 1:1 NAT 可公布可达 IP。UDP 两端口一起设置，防火墙和 NAT 放行同一范围，并留足端口；WSS 反代不转发 RTP。复杂 NAT 和企业网络仍需由宿主提供可达的 TURN 服务与短效 ICE 凭证 |

## 容量和未验收项

- 每条发布和每条订阅各占一个 PeerConnection。一次静音不会停止其他轨道。节点不混音、不转码，屏幕仅发画面，未开放业务数据通道。支持 VP8 simulcast，节点只向每个订阅转发其选定的一层，目前未实现 SVC。
- 尚未完成入会的信令连接使用独立的名额，每节点 64 条，每个客户端 IP 16 条，须在 5 秒内发出有效的入会消息。它们不占用席位。未设置 `PARLEY_RTC_TRUSTED_PROXIES` 时，来自回环和私网地址的连接可能属于同一个反向代理，因此不计入单 IP 限制。节点在反向代理之后时，须设置该项才能按真实客户端 IP 限制。席位已满时节点以 1013 关闭连接，票仍可在有效期内重试。
- 每条媒体连接至多接收 10 个 SSRC 的 RTP 和发往 16 个 SSRC 的 RTCP，足够两层 simulcast 及其 RTX、FEC 和带宽探测使用。超出时节点关闭该连接，受管会议的客户端收到 `transport_failed`。同一连接上第 33 个及以后的 RTCP 发送方会被忽略，只计来自该连接已验证地址的 RTCP。
- 每条媒体连接至多使用 256 个远端地址，包括候选地址和 NAT 重新绑定后的新地址，超出后忽略新地址。使用 `PARLEY_RTC_UDP_PORT` 时，每条连接至多排队 512 个未处理的包，总计不超过 256 KiB，超出的包会被丢弃。
- 每条视频订阅为丢包重传保留最近 2 秒、至多 1,024 个包。重传量至多为该订阅已发送数据的一半，另加 256 KiB 突发，超出的重传请求不予响应，接收端可改为请求关键帧。
- 节点限制为 v1/v2 共 128 条已入会的信令连接、4,096 条 v2 媒体连接，同时至多 32 条 v2 协商，每位成员至多 8 条并行协商。100 人各发一路、全员互订需要 10,000 条媒体连接，超过节点上限。100 席仅是房间席位限制。
- Chromium 中两个受管客户端通过真实 WebRTC 同时传输麦克风、摄像头和共享屏幕。接收端收到音频样本并解码了两个视频源。停止共享后，摄像头和音频继续传输。测试使用模拟设备和 canvas 屏幕源，未触发系统选屏器。可运行 `./test/native/run.sh` 复验。
- [百人压测](load100/README.md)在单节点、11 人发布、每人订阅 9 路视频的配置下连续三轮通过 30 秒稳态门槛。目前没有无缝的跨节点媒体迁移或短效 TURN 凭证下发。真机之间的双向互通、真机麦克风和摄像头、系统投屏授权及撤销、后台行为、弱网恢复、公网质量均待验证。
