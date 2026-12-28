<img align="right" src="https://images.luminyra.dev/luminyra/github/parley/logo-v5.webp" alt="Parley" width="96" height="96">

# Parley

面向外部应用的国内会议服务，兼容的视频会议路径使用自部署 LiveKit；原生双人语音使用独立的 `parley-rtc`。下面是已实现的接口，不是完整生产版本。[目标设计](docs/design.md) 与下列已实现能力分开。

[项目文档](https://luminyra.dev/docs/parley/)

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/parley/cover.webp" alt="两个相向的黄铜传声筒" width="640"></p>

## SDK 接入

| 接入方 | SDK | 安装入口 |
|---|---|---|
| 可信 Go 业务后端 | [parley/sdk](sdk/README.md)：建会、发票、邀请、审批、会控、结束、用量 | 独立的 `sdk` / `api` Go 模块；服务端按需启用 gRPC |
| Web / Electron | [@luminyra/parley-react](clients/react/README.md)：React 组件、状态和 Electron 权限辅助 | 本地 `pnpm pack` 产出 `.tgz`，消费项目使用 `npm install <tgz>` |
| iPhone / iPad | [ParleyVoice、ParleyVoiceUI](clients/apple/README.md)：Swift / SwiftUI | 仓库根 SwiftPM 包；现在可用本地路径，远端按版本接入需要根标签 |
| Android / JVM | [core、voice](clients/android/README.md)：KMP 核心、Android WebRTC 与 Compose | 版本化 Maven 坐标，可先发布到本地目录供独立工程使用 |

这三个终端 SDK 对接的是原生**双人语音**，不是 100 人视频客户端。主持人身份由业务后端验证；终端只接收本场票或访客凭证，不能持有 `parley_sk_`。目前是源码和本地安装入口，尚未发布正式 Go / Swift 标签、npm 或 Maven 包。

## 原生双人语音（不启动 LiveKit）

`parley-rtc` 已支持两人用浏览器收发 Opus、个人及全场禁麦、移出和通过业务后端重新取票的断线重连。运行 `./test/native/run.sh` 可复验直连和强制 TURN；手试及原生模式的启动方式见[双人语音说明](docs/native-audio.md)。原生试点须用独立数据库；以下为兼容的 LiveKit 部署方式。

## 本地运行

需要 Go 1.27、独立 PostgreSQL 数据库和 LiveKit（集成测试使用 PostgreSQL 18、LiveKit 1.14.1）。只跑验证：`./test/integration.sh`。脚本需要 Docker，只在随机回环端口启动临时容器，退出时回收。普通 `go test ./...` 没有临时依赖时会跳过集成用例。

```sh
export PARLEY_DATABASE_URL='postgres://…' # 专用数据库，生产连接需验证 TLS
export CGO_ENABLED=0
go run ./cmd/parley migrate
go run ./cmd/parley app-create example   # 只显示一次应用后端密钥；妥善保管
export PARLEY_LIVEKIT_HTTP='http://127.0.0.1:7880'  # 服务端到 RoomService
export PARLEY_LIVEKIT_WS='ws://127.0.0.1:7880'       # 客户端可达的信令地址
# 设置 PARLEY_LIVEKIT_KEY 和 PARLEY_LIVEKIT_SECRET（至少 32 字节，必须匹配 LiveKit）
go run ./cmd/parley serve                # 默认 127.0.0.1:8080；PARLEY_LISTEN 可覆盖
```

专用 LiveKit 集群必须配置 `room.auto_create: false`，否则旧媒体票可能在删房后重建房间。移出和回收旧票还要求 **`token_revocation.enabled: true`**（默认关闭）；保留吊销记录至少覆盖 LiveKit 自动续发票的最长有效期及时间容差，所有节点同步时钟。保持 `room.enable_remote_unmute: false`。升级旧部署先执行 `parley migrate`，再切换全部实例；不要混跑使用旧席位逻辑的版本。配置 `webhook.api_key` 和指向 Parley `/hooks/livekit` 的内网 URL 以记录实际连接。对外经 HTTPS/WSS；保留 `/v1/backend/` 在可信业务后端，`/hooks/livekit` 仅对 LiveKit 放行。公网入口需单独做来源限流和请求日志脱敏。勿使用开发模式的固定媒体密钥。

## 从创建到入会

所有请求返回 JSON。下表是当前的 HTTP 接口，不要求部署 Ward 或 pier。**应用后端负责验证主持人的身份以及是否属于这场会议**；`ownerId` 只是该后端已验证的用户标识，不可直接取自浏览器。终端不能持有应用密钥。

| 步骤 | 请求 | 凭证与结果 |
|---|---|---|
| 1. 建会 | `POST /v1/backend/meetings`，传 `{"requestId":"order-42","ownerId":"host-1","title":"项目评审","capacity":100}` | 应用 Bearer key。返回 `meetingId` 和本次 `sessionId`；同应用同请求号重试返回原结果，改参数返回 409。 |
| 2. 主持人进房 | `POST /v1/backend/sessions/{sid}/host-ticket` | 应用 key。可信后端把 `{url,token,role}` 交给主持人客户端。 |
| 3. 邀请一个访客 | `POST /v1/backend/sessions/{sid}/invitations` | 应用 key。返回 `guestId` 和 15 分钟有效的单次 `invitation`。每人一份，不是可转发给全组的公用会议号。 |
| 4. 访客签到 | `POST /v1/guest/redeem`，传 `{"displayName":"外部伙伴"}` | `Bearer <invitation>`。一次性兑换本场 `credential`，进入 `waiting`，不是媒体票。兑换响应丢失需重新邀请。 |
| 5. 审批 | `GET /v1/backend/sessions/{sid}/guests`；`POST /v1/backend/sessions/{sid}/guests/{guestId}/admit` 或 `/deny` | 应用 key。并发放行串行检查余量，为主持人预留 1 席。 |
| 6. 访客进房/重连 | `POST /v1/guest/ticket` | `Bearer <credential>`。未放行只返回 `{"state":"waiting"}`，建议每 5 秒轮询。放行后返回 `{url,token,role}`，可交给 LiveKit SDK。 |
| 7. 结束 | `POST /v1/backend/sessions/{sid}/end` | 应用 key。先持久化结束，立即停止发票；后台任务每 5 秒尝试删房并在失败后重试。 |
| 8. 查用量 | `GET /v1/backend/usage?day=2026-12-28` | 应用 key。返回 UTC 当日建场数、观察到的连接数、按日截断的参会人秒。未连媒体的已放行访客不计时。 |

邀请链接由接入应用生成，建议用 URL fragment 传递凭证，前端兑换后清除。不要把邀请、访客 credential、短期媒体票写入日志。访客 credential 不能指定或修改身份、会场、角色，不能签发邀请、创建会议或共享屏幕。媒体票只允许连接指定物理房间，首次建连有效期 90 秒；端上断线重取票时重新检查审批和会议状态。

## 会中控制和席位回收

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/parley/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/parley/demo.webp" alt="Alice 和 Bob 入会后，主持人先单独对 Bob 禁麦，再对全场访客禁麦。" width="840"></a></p>

后端操作均需当前应用的 key，且应用后端必须验证操作者是该场主持人。把 `{sid}` 和 `{guestId}` 换为建会、签到返回的 ID。`GET /v1/backend/sessions/{sid}/guests` 返回每位访客的 `state`、个人 `muted` 和 `mediaPending`。

| 操作 | 请求 | 语义 |
|---|---|---|
| 移出 | `POST /v1/backend/sessions/{sid}/guests/{guestId}/remove` | `removing` 即停止给此访客发票；LiveKit 确认移出并吊销旧票后变 `removed`，本场不能再凭原邀请或 credential 重入。 |
| 个人禁麦 / 解禁 | `POST /v1/backend/sessions/{sid}/guests/{guestId}/mute` 或 `/unmute` | 禁止发布麦克风，保留摄像头和订阅权限。解禁只是允许本人再次开麦，不远程打开麦克风。 |
| 全场访客禁麦 | `POST /v1/backend/sessions/{sid}/microphone-policy`，传 `{"muted":true}` 或 `false` | 对在场和后来获准的访客生效，不影响主持人。只要个人或全场任一策略仍禁麦，就不能发布麦克风。 |
| 主动离会 | `POST /v1/guest/leave`，Bearer 为访客 credential | `releasing` → 吊销并释放席位 → `waiting`。原 credential 还可等候，但须重新审批。重复离会不多退一个席位。 |

**响应确认的是数据库已接受命令，不是媒体端已生效。** 轮询名单查看 `mediaPending`，或等待最终状态。任务持久化，失败会重试；未确认收回前仍占席，避免在故障时超卖。`/v1/guest/ticket` 还可能返回 `{"state":"syncing"}`，表示权限正在切换或旧票正在失效，稍后重试，不是入会失败。

放行后未连入，或入会后失联，保留约 **2 分钟**重连窗口；到期且成功查询确认不在线才回收。轮询领票不会无限延长占席。仍在线的访客不因 webhook 遗失被释放。为主持人预留 1 席。

## 状态对账与边界

- 按场次约每 30 秒查询 LiveKit 的房间和参与者快照；以连接 SID 补进出记录，按数据库修正访客角色、麦克风权限及移出状态。曾存在的房间连续确认缺失超过 2 分钟，结束该场；从未启用媒体的新会议不因此结束。媒体查询失败时不把全员记为离开，不清空席位。
- 多实例用数据库领取有期限的任务，同一场的发票、审批、控制和对账通过同一行锁串行化。后台控制与巡检、结束清理分别运行。数据库和媒体之间不是原子事务，故障或积压时会延后收敛。
- 默认每应用同时 20 场，每场 1–100 席、最长 24 小时，每场累计最多 500 个邀请。用量是运营观测值，不用于结算：若一个短连接的所有 webhook 都丢失，且连接未跨越任何快照，就无法事后还原。
- 尚未交付 Ward 用户自助建会、公共会议号、运营审计与密钥轮换、NATS 推送、sail/deck。上线前还需验证公网限流、数据保留、国内 TURN、100 人容量和三网终端体验。

## 100 人会议压测

[基线结果、验收口径和复现步骤](docs/load100/README.md)。从根目录执行 `./test/load100/run.sh 30`；稳态 30 分钟使用参数 `1800`。这是独立的本地媒体压测，不连接现有部署。
