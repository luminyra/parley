# 受管会议 HTTP 接入

受管会议适用于已有账号、房间和成员权限的应用。业务后端决定谁能进房、谁可以移出或静音他人，并持有邀请、通知和日历记录。Parley 根据可信后端给出的业务用户 ID 签票、控制媒体及查询在线连接。原有的[访客邀请与审批流程](../README.md#从创建到入会)单独使用。

## 创建和恢复绑定

以下请求仅供可信服务端调用。每次都发送 `Authorization: Bearer parley_sk_…`，JSON 请求体使用 `Content-Type: application/json`。应用密钥只对本应用生效。终端仅获得个人媒体票和公开信令 URL。

| 请求 | 行为 |
|---|---|
| `POST /v1/backend/meetings` | 发送 `requestId`、`ownerId`、`title`、`capacity`、`mediaKind`。显式设置 `mediaKind` 为 `audio` 或 `video` 启用受管模式，省略则创建访客会议。返回 `sessionId`、`meetingId`、`ownerId`、`title`、`capacity`、`mediaKind` 和 `closed` 等字段。 |
| `GET /v1/backend/meetings/by-request?requestId=…` | 用同一应用的请求号找回场次，包含已关闭的场次。只有 Parley 返回 `404 PARLEY_NOT_FOUND` 才能确认该请求号没有绑定。 |

将不可变业务房间 ID 用作 `requestId`。重复创建时，所有者、标题、容量和媒体类型均未变则返回原场次，参数冲突返回 `409 PARLEY_CONFLICT`。响应丢失可以用相同请求重试。已关闭的房间仍返回原绑定，另开一场应使用新的请求号。建房时按 `capacity` 在一个媒体节点上预留席位。没有节点能容纳时返回 `503 PARLEY_NO_CAPACITY`，此时没有创建场次，可稍后用同一请求号重试。省略 `capacity` 时采用应用当前的上限，传入的值超过该上限则返回 `429 PARLEY_QUOTA_EXCEEDED`。接入方保存 Parley 服务端点和 `sessionId`，后续会控使用同一实例。媒体房间按场次隔离，成员身份使用业务 `userId`。

## 成员、在线状态和会控

下表路径均接在 `/v1/backend/sessions/{sid}` 之后，`{sid}` 使用创建响应的 `sessionId`。

| 请求 | 成功响应及语义 |
|---|---|
| `POST /member-ticket`，传 `{"userId":"u-42"}`，可附 `displayName` | 返回 `protocol`、`url`、`token`、`role`、`expiresAt`。协议为 `parley-rtc.v2`，首次建连窗口为 45 秒。原生节点签发一次性不透明票。`userId == ownerId` 时角色为 `host`，其余为 `member`。 |
| `GET /members/authorize?userId=…&generation=…` | 当前代次的活跃成员返回 `{"authorized":true}`。`generation` 是正整数。原生节点将授权与代次保存在节点侧，终端不解析票。未授权或代次不符返回 403，已结束或过期返回 410。 |
| `GET /presence` | 返回 `{"observedAt":"…","exists":true,"connections":[{"userId":"u-42","connectionId":"PA_…"}]}`。`observedAt` 为开始查询 SFU 时的 UTC 时间，`connectionId` 标识本次媒体连接。此接口用于观察实际连接，不能代替成员鉴权。 |
| `POST /members/mute`，传 `userId` 的 JSON 对象 | 对活跃成员当时已发布的麦克风轨执行一次静音，成功返回 `{"applied":true}`。在线且没有待静音轨时也可成功。尚未连入而无法查询到参与者时返回 503。成员仍可以自行重新开麦。 |
| `POST /members/leave`，传 `userId` 的 JSON 对象 | 停止当前代次的握手，并断开媒体连接。媒体确认后返回 `{"applied":true}`。业务重新授权后可再领票，新代次递增。若 SFU 刚吊销旧票，新票可能需短暂等待。活跃期间重复领票沿用同一代次。 |
| `POST /members/remove`，传 `userId` 的 JSON 对象 | 撤销本场资格并断开媒体连接。媒体确认后返回 `{"applied":true}`。此后该用户在同一场次领票得到 403。 |
| `POST /speech`，传 `{"on":true}` 或 `false` | 开始或停止把会上说的话送给应用，见[取音频](#取音频)。节点确认后返回 `{"applied":true}`，重复调用结果一样。 |
| `POST /end` | 先持久化关闭状态，停止签票和握手，再删除物理房间。受管会议的 `{"ended":true}` 表示媒体已确认清理或房间已经不存在。 |

`exists:false` 且 `connections:[]` 表示成功查询并确认物理房不存在，逻辑场次可以仍然有效。`exists:true` 也可能没有连接。成员离开后重新激活时，旧代次连接不会作为当前代次报告。媒体查询失败返回 503，场次关闭返回 `410 PARLEY_SESSION_ENDED`。接入方遇到失败或过期的观测时应保留未知状态，不能据此清空成员。

撤权和结束先记录业务决定，媒体故障不会恢复授权。收到 503 时不要报告媒体操作成功，可用同一命令重试。Parley 后台也会重试未完成的断开和删房。允许重新入会的主动离开与同场永久移出应分别调用。

## 取音频

应用可以取得受管会议里每个人说的话，用来转写和写纪要。默认关闭，逐场开启。开启前由应用负责取得许可，并让会上所有人一直看到提示，Parley 不通知参会人。

`POST /speech` 的结果：

| 响应 | 含义 |
|---|---|
| `{"applied":true}` | 节点已确认。已经开着的麦克风立即开始，之后入会或重新开麦的人自动包含在内。会上没有人时也可以开启。 |
| `503 PARLEY_MEDIA_UNAVAILABLE` | 节点没有确认。Parley 已保存想要的状态，之后会自行应用，接入方仍应重试到成功。**放弃开启时须传 `{"on":false}`**，否则可能稍后生效。 |
| `501 PARLEY_SPEECH_UNSUPPORTED` | 节点没有配置接收地址，或版本太旧。不保留开启状态，重试没有用。 |
| `403`、`410` | 分别表示访客会议和已结束的场次。 |

节点重启或场次改派后，Parley 在下一次签票或房间检查时重新开启，房间检查约每 30 秒一次。节点异常退出会丢失当时还没送出的声音。

### 接收语音

RTC 节点把片段 `POST` 到 `PARLEY_RTC_SPEECH_URL`，正文是一个完整的 Ogg Opus 文件，不超过 1 MiB。

| 请求头 | 值 |
|---|---|
| `Authorization` | `Bearer <PARLEY_RTC_SPEECH_KEY>` |
| `Content-Type` | `audio/ogg` |
| `Parley-Session` | `sessionId` |
| `Parley-Identity` | 说话人的 `userId` |
| `Parley-Segment` | 片段的 UUID，重试时不变，用来去重 |
| `Parley-Start` | 片段开始的 UTC 时间，RFC 3339，精确到毫秒，以节点的时钟为准 |
| `Parley-Duration-Ms` | 时长，单位毫秒 |

- 返回 204 表示已收下。返回 410 表示这场不再需要，节点停止取音频，直到应用再次开启。其他 4xx 不重试。网络错误、超过 10 秒没有响应和 5xx 会退避重试，最多 2 分钟。
- 关闭或结束后，这场的片段都送完或放弃了，节点再以 `Content-Type: application/json` 发送 `{"sessionId":"…","done":true}`，重试规则相同。节点异常退出时不会有这条消息，接收方须自己设等待上限。改派后旧节点不发，正常停止的节点会发，即使场次随后在别的节点继续。因此只在已关闭或已结束时采信它。
- 片段可能乱序到达，按 `Parley-Start` 排序。

### 怎样切分

- 每段只有一个人的声音。停顿约 1.2 秒切开，较短的停顿留在段内。一段最长 60 秒，超过 45 秒后遇到 0.4 秒的停顿就切。关麦、离开、关闭和结束时立即切。开头多留约 0.3 秒，结尾最多 0.4 秒。几乎没有人声的不送。
- 依据是客户端随每个包发来的音量（RFC 6464）。节点配置了接收地址时才在麦克风发布中协商，不转发给其他人。客户端不带音量时，按静音期间不发包和 60 秒上限切分，背景噪声也会送出。
- 节点不解码。丢失的包和静音期间没有发的包在文件里补成空帧，时长与实际一致。

### 内存和隐私

声音只在节点内存里，送达或放弃后即丢弃，不写磁盘，也不进日志。每场最多占 16 MiB，每个节点 64 MiB，超出时丢弃最早的片段并记录数量。接收方变慢或没有响应时通话不受影响。节点停止时用最多 4 秒送完剩下的，配置了 `PARLEY_RTC_DRAIN_WAIT` 时在排空期间送完。

## 信令和部署

终端使用个人票中的公开地址连接 `/rtc/v2`。业务后端须在每次签票和断线重连前核验成员身份及房间权限。RTC 节点消费一次性票。配置公开 Origin、ICE、UDP 防火墙和私有管理口见[网络部署](native-meetings.md#独立部署和网络)。公网部署使用 WSS。

## 能力边界

- 受管会议统一使用原生 v2。`audio` 只允许发布麦克风，`video` 还允许发布摄像头和屏幕画面。受管票没有屏幕共享音频和数据发布权限。原生 `parley-rtc.v1` 单独服务于[双人访客语音](native-audio.md)。
- 默认每应用同时开放 20 场，每场最多 100 席，主持人预留 1 席。运营人员可以[按应用调低席位上限](../README.md#房间上限)，只影响之后新建的房间。受管场初始有效期 24 小时，成功的成员签票、握手授权或在线查询可续期。剩余不足或等于 23 小时时才续至 24 小时，因此持续活跃的会议可以超过一天。业务结束后应主动调用 `/end`。
- 这些成员接口目前仅提供 HTTP，现有 gRPC 契约和 Go SDK 未覆盖受管模式。统计沿用 `GET /v1/backend/usage?day=YYYY-MM-DD`，按 UTC 天提供观测用量，不足以作为精确账单。
- [100 人压测基线](load100/README.md)覆盖独立本地 SFU 的特定负载。受管 API 的完整业务链路、国内跨网 TURN、终端媒体体验和线上容量仍需在目标环境验收。
