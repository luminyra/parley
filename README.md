<img align="right" src="https://images.luminyra.dev/luminyra/github/parley/logo-v5.webp" alt="Parley" width="96" height="96">

# Parley

Parley 是面向业务应用的音视频与会议中台，提供语音通话、视频通话、屏幕共享和会议管理。业务后端通过 `parley` 管理成员、席位和权限，客户端通过 Parley 自有的 `parley-rtc` 节点收发媒体。[架构与边界](docs/design.md)

[项目文档](https://luminyra.dev/docs/parley/)

已有成员身份和权限系统的应用可使用[受管会议 HTTP 接入](docs/managed-meetings.md)，下文的邀请与审批流程适用于访客会议。

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/parley/cover.webp" alt="两个相向的黄铜传声筒" width="640"></p>

## SDK 接入

| 接入方 | SDK | 安装入口 |
|---|---|---|
| 可信 Go 业务后端 | [parley/sdk](sdk/go/README.md)：建会、发票、邀请、审批、会控、结束、用量 | 独立的 `sdk` / `api` Go 模块；服务端按需启用 gRPC |
| Web / Electron | [@luminyra/parley-react](sdk/react/README.md)：React 组件、状态和 Electron 权限辅助 | 本地 `pnpm pack` 产出 `.tgz`，消费项目使用 `npm install <tgz>` |
| iPhone / iPad | [ParleyVoice、ParleyVoiceUI](sdk/swift/README.md)：Swift / SwiftUI | 仓库根 SwiftPM 包；远端依赖使用根标签 `0.1.0`（`v0.1.0`） |
| Android / JVM | [core、voice](sdk/kotlin/README.md)：KMP 核心、Android WebRTC 与 Compose | 版本化 Maven 坐标，可先发布到本地目录供独立工程使用 |

三个终端 SDK 均提供[原生受管多人会议](docs/native-meetings.md)和双人访客语音的入口。100 席是受管房间的席位上限。[百人测试](docs/load100/README.md)只覆盖 11 人发布、每人订阅 9 路视频的单场负载，未验证 100 人同时开摄像头、多场并发或公网。主持人身份由业务后端验证；终端只接收本场票或访客凭证，不能持有 `parley_sk_`。Go 后端可安装 `github.com/luminyra/parley/sdk/go@latest`。React 与 Android 使用上表的本地打包入口，未发布到 npm 或公共 Maven 仓库。

## 语音、视频和屏幕共享

受管房间走 `parley-rtc.v2`。音频房仅允许麦克风，视频房还允许同时发布摄像头和屏幕画面。成员可分别订阅每条轨道。支持 VP8 双层的摄像头和屏幕默认按接收质量自动切换清晰度，也可逐轨锁定低清或高清。签票、各端 SDK、网络部署与容量限制见[原生多人接入说明](docs/native-meetings.md)，弱网实测条件和恢复指标见[性能与验收记录](docs/performance.md#弱网下的媒体恢复)。

需要会议转写或纪要的应用可以逐场调用 `POST /v1/backend/sessions/{sid}/speech`，由 RTC 节点把每个人说的话分段送到 `PARLEY_RTC_SPEECH_URL`，以 `PARLEY_RTC_SPEECH_KEY` 认证。默认关闭，声音不写磁盘。接口、回调和切分规则见[取音频](docs/managed-meetings.md#取音频)。

### 双人访客语音

`parley-rtc` 已支持两人用浏览器收发 Opus、个人及全场禁麦、移出和通过业务后端重新取票的断线重连。运行 `./test/native/run.sh` 可复验直连和强制 TURN；手试及原生模式的启动方式见[双人语音说明](docs/native-audio.md)。

## 本地运行

需要 Go 1.27 和专用 PostgreSQL 数据库。在启动两个进程前设置同一份配置。管理密钥只生成一次，两端共用，不能发给客户端。

```sh
export PARLEY_DATABASE_URL='postgres://…'
export PARLEY_RTC_KEY="$(openssl rand -hex 32)"
export PARLEY_RTC_ADMIN_URL=http://127.0.0.1:7881
go run ./cmd/parley migrate
go run ./cmd/parley app-create example   # 单次输出应用密钥，交给可信业务后端
go run ./cmd/parley-rtc &                # 默认公开监听为回环 7880，管理监听为回环 7881
go run ./cmd/parley serve                # 默认业务监听为回环 8080
```

`parley migrate` 通过 Cask 执行[版本迁移](internal/adapter/persistence/migrations)。首次执行兼容已有的 Parley 表，后续执行会核对迁移历史并跳过已应用的版本。请勿与其他服务共用同一张 `cask_migrations` 表。发生版本冲突时，先核对连接的数据库和 schema，再检查迁移历史。

`make check` 运行格式、静态检查、单元测试和一次性数据库集成测试，`make browser`、`make react`、`make android` 分别检查真实浏览器媒体和两个客户端，`make image` 构建两个服务的镜像，`make help` 列出全部目标。只跑数据库集成测试用 `./test/integration.sh`。部署到公网时使用 HTTPS/WSS，为媒体配置可达的 ICE 地址，限制管理口只对控制面开放。若已有使用旧协议的部署，先升级接入方、排空在途场次、备份数据库，再迁移和切换两个服务。旧客户端和已签发的旧协议票无法接入新节点。

## 从创建到入会

所有请求返回 JSON。下表是当前的 HTTP 接口，不要求部署 Ward 或 pier。**应用后端负责验证主持人的身份以及是否属于这场会议**；`ownerId` 只是该后端已验证的用户标识，不可直接取自浏览器。终端不能持有应用密钥。

| 步骤 | 请求 | 凭证与结果 |
|---|---|---|
| 1. 建会 | `POST /v1/backend/meetings`，传 `{"requestId":"order-42","ownerId":"host-1","title":"项目评审","capacity":2}` | 应用 Bearer key。返回 `meetingId` 和本次 `sessionId`；同应用同请求号重试返回原结果，改参数返回 409。 |
| 2. 主持人进房 | `POST /v1/backend/sessions/{sid}/host-ticket` | 应用 key。可信后端把 `{protocol,url,token,role}` 交给主持人客户端。 |
| 3. 邀请一个访客 | `POST /v1/backend/sessions/{sid}/invitations` | 应用 key。返回 `guestId` 和 15 分钟有效的单次 `invitation`。每人一份，不是可转发给全组的公用会议号。 |
| 4. 访客签到 | `POST /v1/guest/redeem`，传 `{"displayName":"外部伙伴"}` | `Bearer <invitation>`。一次性兑换本场 `credential`，进入 `waiting`，不是媒体票。兑换响应丢失需重新邀请。 |
| 5. 审批 | `GET /v1/backend/sessions/{sid}/guests`；`POST /v1/backend/sessions/{sid}/guests/{guestId}/admit` 或 `/deny` | 应用 key。并发放行串行检查余量，为主持人预留 1 席。 |
| 6. 访客进房/重连 | `POST /v1/guest/ticket` | `Bearer <credential>`。未放行只返回 `{"state":"waiting"}`，建议每 5 秒轮询。放行后返回 `{protocol,url,token,role}`，交给 Parley 双人语音客户端。 |
| 7. 结束 | `POST /v1/backend/sessions/{sid}/end` | 应用 key。先持久化结束，立即停止发票；后台任务每 5 秒尝试删房并在失败后重试。 |
| 8. 查用量 | `GET /v1/backend/usage?day=2026-12-28` | 应用 key。返回 UTC 当日建场数、观察到的连接数、按日截断的参会人秒。未连媒体的已放行访客不计时。 |

邀请链接由接入应用生成，建议用 URL fragment 传递凭证，前端兑换后清除。不要把邀请、访客 credential、短期媒体票写入日志。访客 credential 不能指定或修改身份、会场、角色，不能签发邀请、创建会议或共享屏幕。媒体票只允许连接指定物理房间，首次建连有效期 90 秒；端上断线重取票时重新检查审批和会议状态。

## 会中控制和席位回收

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/parley/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/parley/demo.webp" alt="Alice 和 Bob 入会后，主持人先单独对 Bob 禁麦，再对全场访客禁麦。" width="840"></a></p>

后端操作均需当前应用的 key，且应用后端必须验证操作者是该场主持人。把 `{sid}` 和 `{guestId}` 换为建会、签到返回的 ID。`GET /v1/backend/sessions/{sid}/guests` 返回每位访客的 `state`、个人 `muted` 和 `mediaPending`。

| 操作 | 请求 | 语义 |
|---|---|---|
| 移出 | `POST /v1/backend/sessions/{sid}/guests/{guestId}/remove` | `removing` 即停止给此访客发票；媒体节点确认移出并吊销旧票后变 `removed`，本场不能再凭原邀请或 credential 重入。 |
| 个人禁麦 / 解禁 | `POST /v1/backend/sessions/{sid}/guests/{guestId}/mute` 或 `/unmute` | 禁止发布麦克风，仍可收听。解禁只是允许本人再次开麦，不远程打开麦克风。 |
| 全场访客禁麦 | `POST /v1/backend/sessions/{sid}/microphone-policy`，传 `{"muted":true}` 或 `false` | 对在场和后来获准的访客生效，不影响主持人。只要个人或全场任一策略仍禁麦，就不能发布麦克风。 |
| 主动离会 | `POST /v1/guest/leave`，Bearer 为访客 credential | `releasing` → 吊销并释放席位 → `waiting`。原 credential 还可等候，但须重新审批。重复离会不多退一个席位。 |

**响应确认的是数据库已接受命令，不是媒体端已生效。** 轮询名单查看 `mediaPending`，或等待最终状态。任务持久化，失败会重试；未确认收回前仍占席，避免在故障时超卖。`/v1/guest/ticket` 还可能返回 `{"state":"syncing"}`，表示权限正在切换或旧票正在失效，稍后重试，不是入会失败。

放行后未连入，或入会后失联，保留约 **2 分钟**重连窗口；到期且成功查询确认不在线才回收。轮询领票不会无限延长占席。节点快照仍显示在线的访客继续占席。为主持人预留 1 席。

## 状态对账与边界

- 签票、禁麦、移出和删房调用媒体节点时不占用数据库事务或行锁。返回后重新检查场次，期间已撤权或换节点的结果作废。每个节点有独立的任务队列和熔断，一个节点失联不影响其他节点上的房间。
- 按场次约每 30 秒查询媒体节点的房间和参与者快照；以连接 SID 补进出记录，按数据库修正访客角色、麦克风权限及移出状态。曾存在的房间连续确认缺失超过 2 分钟，结束该场；从未启用媒体的新会议不因此结束。媒体查询失败时不把全员记为离开，不清空席位。
- 多实例用数据库领取有期限的任务，同一场的发票、审批、控制和对账通过同一行锁串行化。后台控制与巡检、结束清理分别运行。数据库和媒体之间不是原子事务，故障或积压时会延后收敛。
- 默认每应用同时 20 场，访客场最多 2 席、最长 24 小时，受管场支持 1–100 席及活跃续期，每场累计最多 500 个邀请。席位和邀请的上限可以[按应用调低](#房间上限)。用量是运营观测值，不用于结算：若短连接未跨越任何快照，就无法事后还原。
- 尚未交付 Ward 用户自助建会、公共会议号、运营审计与密钥轮换、NATS 推送。上线前还需验证公网限流、数据保留、国内 TURN、目标服务器上的百人长测和三网终端体验。

## Deck 音视频与会议

从 Deck 的 `#/parley` 选择应用，可以查看开放房间数与配额，以及 UTC 当日的新建房间数、观测连接数和参会人秒数。开放数包含尚未到期且当前无连接的房间。部署时先执行 `parley migrate`，再更新 RTC 节点和 Parley API，再更新 Deck。启用时，在 Parley 同时设置以下环境变量。三项均未设置时，管理接口保持关闭。

- `PARLEY_WARD_ISSUER` 为签发运营账号令牌的 Ward issuer。
- `PARLEY_ADMIN_APP` 为 Deck 使用的 Ward 运营应用 ID。
- `PARLEY_ADMIN_TENANTS` 为空格分隔的 Parley 应用 ID，须与 Deck 应用选择器中的 ID 一致。

运营应用中持有 `parley_admin` 角色的用户可读取委派范围内已注册应用的房间记录和媒体活动。Deck 的 `PARLEY_SERVER` 指向 Parley 服务根地址。管理接口不提供会议控制、访客凭据或媒体票据。

房间详情列出房主和持久成员的业务身份。具备 `parley_admin` 和 `parley_link_users` 的运营人员可以为其关联同一应用的 Ward 用户或解除关联。建立关联时，Parley 使用当前运营令牌向 `PARLEY_WARD_ISSUER` 下的 `/v1/apps/{app}/users/{user}` 核实用户，部署需允许访问该路径并赋予该运营账号相应 Ward 查阅权限。每个业务身份在一个应用内至多关联一位用户。该关联适用于该身份在此应用中的历史和后续房间，不授予入会、发言或主持权限，临时访客不参与关联。

查看详情和刷新媒体状态均不续租、不修改成员，也不签发媒体票据。

### 房间上限

在 Deck 选择应用后，可以设置该应用每场会议的最多人数（含主持人，2–100）和每场累计最多邀请数（1–500）。默认是 100 和 500，也就是 Parley 支持的最大值，因此只能调低。升级不改变已有应用的上限。

修改需要在 `parley_admin` 之外另有 `parley_settings` 角色，升级后须在 Ward 的运营应用中授予。只有前者的账号仍可查看。保存后立即生效，并记录操作人的 Ward 用户 ID、时间和前后的值。

- **最多人数**只约束之后新建的房间。已有的房间保留创建时的席位数，会中的人不受影响，后来的人仍可加入到原来的席位数，用同一请求号重试也返回原房间。
- 新建时不传 `capacity` 的受管房间采用当前上限。**传入的 `capacity` 超过上限时，建房返回 `429 PARLEY_QUOTA_EXCEEDED`**，不会自动减少席位。调低前先确认应用后端传的数值。双人访客场始终最多 2 席。
- **最多邀请数**对开放中的房间同样生效。已发出的邀请和已入会的访客不受影响，累计数达到新上限后不能再发新邀请，返回 `429 PARLEY_QUOTA_EXCEEDED`。

媒体、中继和超时等运行参数不在这里，仍由部署配置决定。

### 运营接口

| 接口 | 用途 |
| --- | --- |
| `GET /v1/admin/settings?app_id=ID` | 返回 `settings`（`maxParticipants`、`maxInvitations`、`revision`）、可设置的范围 `ranges`、最近 10 次修改 `changes` 和当前账号能否修改 `canChange`。 |
| `POST /v1/admin/settings?app_id=ID` | 以 `{"maxParticipants":50,"maxInvitations":100,"revision":1}` 整体替换设置，返回新的 `revision`。读取之后设置已被他人修改时返回 409。 |
| `GET /v1/admin/sessions?app_id=ID` | 每页 20 条，按创建时间倒序。可按 `kind`（guest、audio、video）、`status`（open、ended、expired）和标题或 ID 子串 `q` 筛选。将返回的 `next` 传为 `before` 可取下一页。 |
| `GET /v1/admin/sessions/{sid}/presence?app_id=ID` | 读取一次 RTC 快照，返回采样时间、节点上的媒体房间是否存在、连接身份和已发布的麦克风、摄像头、屏幕轨道。未上报轨道时 `published` 为 null。房间已结束或过期返回 410，节点暂不可用返回 503。 |
| `GET /v1/admin/sessions/{sid}/people?app_id=ID` | 房主和成员及其已关联的用户 ID，可用 `offset` 按 20 条分页。 |
| `POST / DELETE /v1/admin/sessions/{sid}/user-links?app_id=ID` | 以 `{"identity":"业务身份","userId":"Ward UUID"}` 建立或解除关联，禁止覆盖已有归属。 |
| `GET /v1/admin/users/{user}/sessions?app_id=ID` | 用户档案中的关联房间，支持与应用房间列表相同的筛选和分页。 |

保存设置、开通应用和修改关联均在日志中记录操作人、接口和结果，不含参数。

### 用 AI 操作（MCP）

启用管理接口后，同一监听地址的 `/console/mcp` 以 MCP（Streamable HTTP）工具的形式提供上述全部接口，如 `list_sessions`、`update_settings`，供 [Deck](https://github.com/luminyra/deck) 的 MCP 入口使用。调用时使用运营人员自己的 Ward 令牌，在进程内交给同一个处理器，因此角色、委派范围和版本检查与 Deck 完全相同。变更直接生效，没有额外确认。

经 AI 所做的设置修改在 `changes` 中多一个 `via`，内容为 `mcp` 加客户端名，日志中的 `via` 相同。操作人仍是运营人员本人。

### 从 Deck 开通应用

1. 在 Parley 部署的 `PARLEY_ADMIN_TENANTS` 中加入目标 Ward 应用 ID，保留已有委派并重启服务。该列表决定哪些应用可由运营账号查看或开通。
2. 只向需要开通权限的人员授予运营应用的 `parley_admin` 和 `parley_enroll` 两个角色。仅有前一角色的账号仍然只读。机器令牌及应用后端密钥不能用于开通。
3. 操作员在 Deck 确认开通后，将首次返回的 `backend_key` 直接交付给目标应用后端的密钥存储。请勿将密钥写入日志或前端配置。Parley 只保存密钥摘要，不提供查看或轮换已有密钥的管理接口。若首次响应丢失，请先检查应用是否已注册，再联系部署管理员处理密钥交付。

| 接口 | 行为 |
| --- | --- |
| `GET /v1/admin/operator` | 返回当前可见的已注册应用 ID。具备开通权限时另有 `can_enroll: true`，即使当前尚无已注册应用。 |
| `GET /v1/admin/enrollments?app_id=ID` | 返回 `enabled`（是否已注册）和 `can_enroll`（是否有开通权限）。未委派的 ID 返回 403。 |
| `POST /v1/admin/enrollments` | 请求体为 `{"app_id":"ID"}`。首次成功返回 HTTP 200、`enabled: true` 和一次性 `backend_key`。已开通时仅返回 `enabled: true`。并发请求中仅创建成功的请求会收到密钥。 |

上述响应均带 `Cache-Control: no-store`。部署管理员仍可使用 `parley app-create APP_ID` 从命令行注册；该命令和 Deck 使用同一份租户记录。

## 受管视频百人压测

[音视频与会议性能与验收记录](docs/performance.md)区分单次入会、订阅恢复、节点包级开销和管理查询，也列出仍需真机及目标网络验证的项目。

[基线结果、验收口径和复现步骤](docs/load100/README.md)。从根目录执行 `./test/load100/run.sh 30`；稳态 30 分钟使用参数 `1800`。这是独立的本地媒体压测，不连接现有部署。

## 许可证

[MIT](LICENSE)
