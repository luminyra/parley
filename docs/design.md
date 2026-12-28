# Parley 设计文档

Parley 是 Luminyra 的会议服务。用户凭会议号或链接入会，进行音视频通话和屏幕共享。Parley 管会议、权限和记录，当前音视频由自部署的 LiveKit 转发。已决定完整移除 LiveKit；目标架构与切换验收见[第 16 节](#16-完整移除-livekit)。

- 状态：M1 后端开发中。本文描述目标架构；已交付接口、限制与验证方法以 [README](../README.md) 为准。
- 日期：2026-12-28
- 依据：LiveKit 1.14.1 源码（59d5b8c）与官方自部署文档，以及工作区内各服务的现状

文中标「待测」的内容还没有验证，不能当作已知事实使用。第 2–13 节涉及 LiveKit 的配置、调用与指标描述旧栈基线，不是新媒体节点的接口规范。

## 1. 范围

### 前提

| 前提 | 来源 |
| --- | --- |
| 用户在国内 | 已确认 |
| 单场会议最多 100 人 | 已确认 |
| 对外提供，按应用隔离数据、配额和用量 | 已确认 |
| 支持免注册访客入会 | 已确认；访客不需要也不会获得 Ward 账号 |

### 第一版做什么

创建会议、凭号入会、麦克风、摄像头、屏幕共享、等候室、会控、参会记录、用量统计、deck 管理页。

### 后续做什么

录制、会中聊天、字幕和纪要、预约和周期会议。顺序见 [14](#14-里程碑)。

### 第一版不做什么

| 不做 | 理由 |
| --- | --- |
| 跨节点拆分房间、多地区级联 | 100 人的会议一台机器放得下 |
| fork LiveKit 或自研 WebRTC 协议栈 | 目标是基于上游 Pion 实现自己的 SFU，不继承 LiveKit 代码或信令 |
| 实现通用媒体引擎框架 | 先隔离业务 API 与媒体 SDK，不预先复制 LiveKit 的全部接口 |
| 来电振铃 | 会议靠号码和链接入会。国内离线来电还涉及厂商推送和 CallKit 限制，单独立项 |
| 电话入会、直播 | 没有明确需求 |

## 2. 总体架构

```
             旧栈客户端方案：LiveKit SDK
        业务请求 │        ▲ 推送          │ 信令 WSS、媒体 UDP/TCP
                ▼        │               ▼
              quay      pier      ┌─────────────────┐
                │        ▲        │ LiveKit 节点 × 2  │◀──▶ Redis
                ▼        │        └─────────────────┘
        ┌────────────────┴──┐ 建房、会控  ▲   │ webhook
        │      parley       ├───────────┘   │
        │  （可多副本，无状态） │◀──────────────┘
        └──┬─────────────┬──┘
           ▼             ▼ outbox
      PostgreSQL     NATS：设备推送、业务事件

  后续加入：egress（录制）、scribe（字幕），均为独立机器上的独立进程
```

三条原则：

1. **Parley 是业务事实的唯一来源。** 谁能入会、谁是主持人、会议是否结束，以 PostgreSQL 为准。LiveKit 只是执行者。
2. **媒体不经过 Parley。** Parley 停机时，进行中的会议继续，只是不能新入会和会控。
3. **物理房间名不是业务标识。** 业务用 Parley 的 Session ID；媒体 SDK 获得连接地址和短期入会票。票中可能包含房间名，应用不解析或依赖它；服务端签发密钥不下发。

### 复用的组件

| 组件 | 用途 |
| --- | --- |
| ward | 登录、令牌校验、`user.deleted` 和 `app.deleted` 事件 |
| quay、pier | HTTP 网关、向设备推送 |
| cask、writ、dove | 数据库、命令层、事务内 outbox |
| resil、tick、wake | 限流、定时任务、审计日志 |
| ordo、mark | 内部 ID、会议号 |
| silo | 录制文件的预签名下载 |
| conf、srv、obs、errs、veto | 配置、生命周期、观测、错误、校验 |

代码结构沿用 lark：`cmd/parley`、`internal/{domain,application,adapter,port}`、`api/proto`、`event`、`sdk`、`test`、`deploy`。

不使用 badge：会议角色只有三种，判断角色即可，badge 的文档也建议这种情况不要用它。

## 3. 领域模型

```
App 1 ── n Meeting 1 ── n Session 1 ── n Participant 1 ── n Presence
                               └── n Recording
```

| 概念 | 含义 |
| --- | --- |
| Meeting | 一个会议号及其设置，可以反复使用 |
| Session | 会议实际开的一场，只绑定一个媒体引擎；当前对应一个 LiveKit 房间 |
| Participant | 某用户在某场里的身份：角色、状态 |
| Presence | 一次连接的进出时间。断线重进会有多条 |
| Recording | 某场的一次录制 |

把 Meeting 和 Session 分开，是为了以后加周期会议时不必迁移数据：每周例会是一个 Meeting，每周开一次就是一个 Session。

### Session 状态

```
opening ──▶ active ──▶ ended
   └──────────────────────▲
```

- `opening`：已写库，LiveKit 房间还没确认建好。
- `active`：房间已建好。
- `ended`：终态。原因是 `host_ended`、`empty`、`max_duration`、`operator` 或 `failed`。

一个 Meeting 同时最多有一个未结束的 Session，由数据库唯一索引保证。

### Participant 状态

```
waiting ──▶ admitted ──▶ joined ◀──▶ left
   │            │           │
   ▼            └─────┬─────┘
rejected              ▼
                   removed
```

- `admitted`：拿到了 token，还没连上。占一个名额，2 分钟内没连上就释放。
- `removed`：本场不能再进，除非主持人撤销。

### 角色

| 能力 | 主持人 | 联席主持人 | 成员 |
| --- | --- | --- | --- |
| 发言、开摄像头、共享屏幕 | ✓ | ✓ | 视会议设置 |
| 静音他人、全员静音 | ✓ | ✓ | |
| 等候室放行、移出、锁定会议 | ✓ | ✓ | |
| 设置联席主持人、转让主持人 | ✓ | | |
| 开始和停止录制 | ✓ | ✓ | |
| 结束会议 | ✓ | | |

会议创建者入会即为主持人。主持人离开 60 秒未回，自动交给最早入会的联席主持人，没有则交给最早入会的已认证成员（不含访客）；仅剩访客时不转让。创建者回来时不自动收回，但可以主动收回。

## 4. 数据库

只列关键列。时间一律 `TIMESTAMPTZ`，ID 列用 `COLLATE "C"`，与 lark 一致。

```sql
CREATE TABLE apps (
    app_id     TEXT PRIMARY KEY,
    enabled    BOOLEAN NOT NULL,
    settings   JSONB   NOT NULL,          -- 配额和默认设置，见第 11 节
    revision   BIGINT  NOT NULL
);

CREATE TABLE meetings (
    id         BIGINT PRIMARY KEY,        -- ordo
    app_id     TEXT   NOT NULL REFERENCES apps (app_id),
    number     TEXT   NOT NULL,           -- 9 位数字，随机
    title      TEXT   NOT NULL,
    owner_id   TEXT   NOT NULL,           -- ward 用户
    passcode   TEXT   NOT NULL DEFAULT '',-- 用 [secrets] 的密钥加密
    settings   JSONB  NOT NULL,           -- 等候室、入会静音、成员可否共享等
    client_id  TEXT   NOT NULL,           -- 客户端生成，创建重试不重复
    created_at TIMESTAMPTZ NOT NULL,
    closed_at  TIMESTAMPTZ,
    UNIQUE (app_id, number),
    UNIQUE (app_id, owner_id, client_id)
);

CREATE TABLE sessions (
    id         BIGINT PRIMARY KEY,
    app_id     TEXT   NOT NULL,
    meeting_id BIGINT NOT NULL REFERENCES meetings (id),
    cluster    TEXT   NOT NULL,           -- 配置里的 LiveKit 集群名
    room       TEXT   NOT NULL UNIQUE,    -- 随机值，不含业务信息
    state      TEXT   NOT NULL,
    locked     BOOLEAN NOT NULL DEFAULT FALSE,
    all_muted  BOOLEAN NOT NULL DEFAULT FALSE,
    host_id    TEXT   NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at   TIMESTAMPTZ,
    end_reason TEXT   NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX sessions_one_open ON sessions (meeting_id) WHERE state <> 'ended';

CREATE TABLE participants (
    session_id     BIGINT NOT NULL REFERENCES sessions (id),
    user_id        TEXT   NOT NULL,
    name           TEXT   NOT NULL,       -- 入会时的显示名
    role           TEXT   NOT NULL,       -- host、cohost、member
    state          TEXT   NOT NULL,
    admitted_until TIMESTAMPTZ,
    first_joined_at TIMESTAMPTZ,
    PRIMARY KEY (session_id, user_id)
);

CREATE TABLE presences (
    participant_sid TEXT PRIMARY KEY,     -- LiveKit 每次连接的 ID
    session_id BIGINT NOT NULL,
    user_id    TEXT   NOT NULL,
    joined_at  TIMESTAMPTZ NOT NULL,
    left_at    TIMESTAMPTZ
);

CREATE TABLE usage_daily (
    app_id TEXT NOT NULL,
    day    DATE NOT NULL,                 -- 按 UTC
    participant_seconds BIGINT NOT NULL,
    sessions            BIGINT NOT NULL,
    PRIMARY KEY (app_id, day)
);
```

另有 `app_keys`、`settings_revision`、两张 outbox 表和 wake 审计表，做法与 lark 相同。`recordings` 在第二阶段加入。

`cluster` 列现在只有一个值。以后加集群时，新会议按配置选集群，旧数据不用动。

## 5. 接口

gRPC 定义，经 quay 提供 HTTP/JSON。proto 包为 `parley.v1` 和 `parley.admin.v1`。

### 访客身份（已确定）

外部应用后端为每位受邀人领取一份单次邀请，前端通过链接片段接收，不把秘密放在查询串。访客填写显示名，兑换本场专用凭证；在等候室获准后才可领取媒体票。姓名不是身份：同名访客对应不同随机 ID。主持人的名额计入 100 人上限，访客不能建会、审批或自动继任主持人。应用密钥只能留在后端；该后端必须先校验当前用户确实有权主持此场。

### 用户接口

| 方法 | HTTP | 谁可以调 |
| --- | --- | --- |
| `CreateMeeting` | `POST /v1/meetings` | 登录用户 |
| `GetMeeting`、`UpdateMeeting`、`CloseMeeting` | `/v1/meetings/{id}` | 创建者 |
| `ListMeetings` | `GET /v1/meetings` | 自己创建或参加过的 |
| `Join` | `POST /v1/meetings:join` | 登录用户，传会议号和密码 |
| `Leave` | `POST /v1/sessions/{id}:leave` | 参会者 |
| `Admit`、`Reject` | `POST /v1/sessions/{id}/waiting:admit` 等 | 主持人、联席 |
| `MuteParticipant`、`MuteAll` | `POST /v1/sessions/{id}:muteAll` 等 | 主持人、联席 |
| `RemoveParticipant` | `POST /v1/sessions/{id}/participants/{user}:remove` | 主持人、联席 |
| `SetRole`、`TransferHost` | 同上 | 主持人 |
| `UpdateSession` | `PATCH /v1/sessions/{id}` | 主持人、联席，锁定和发言设置 |
| `RaiseHand` | `POST /v1/sessions/{id}:raiseHand` | 参会者 |
| `EndSession` | `POST /v1/sessions/{id}:end` | 主持人 |

`Join` 的结果是二选一：

```jsonc
{ "sessionId": "…", "admitted": { "url": "wss://rtc.example.com", "token": "…", "role": "MEMBER" } }
{ "sessionId": "…", "waiting": {} }
```

### 应用后端接口

凭 `parley_sk_` 密钥调用：代用户创建会议、查询会议和参会记录、结束会议。

### 运营接口

供 deck 使用：应用和配额设置、会议列表、场次详情、移出、强制结束、用量、审计日志。

### 推送和事件

房间内的状态由 LiveKit 直接同步给所有人，不走 pier。pier 只推送给**还不在房间里**的人，以及需要行动的主持人：

| 推送 | 收件人 |
| --- | --- |
| 有人在等候室 | 主持人、联席 |
| 已放行、已拒绝 | 等候者 |
| 会议已结束 | 等候者 |

pier 的服务号由平台配置分配，lark 已占用 1，其余的实现前再核对。

发给应用后端的事件：`session.started`、`session.ended`、`participant.joined`、`participant.left`，后续增加 `recording.ready`。事件至少送达一次，消费方按事件 ID 去重。

### 主要错误码

`PARLEY_NOT_FOUND`、`PARLEY_WRONG_PASSCODE`、`PARLEY_LOCKED`、`PARLEY_FULL`、`PARLEY_REMOVED`、`PARLEY_NOT_HOST`、`PARLEY_SESSION_ENDED`、`PARLEY_QUOTA_EXCEEDED`、`PARLEY_RATE_LIMITED`、`PARLEY_MEDIA_UNAVAILABLE`、`PARLEY_UNKNOWN_APP`。

会议号不存在和密码错误，对没有密码的调用者返回同样的结果，避免探测会议号。

## 6. 关键流程

### 入会

1. 校验 ward 令牌、应用是否启用、会议号、密码。
2. 在一个事务里：
   - 没有未结束的 Session 就创建一个，状态为 `opening`。并发创建由唯一索引挡住，输的一方改为读取已有的。
   - 锁住 Session 行，检查锁定、移出和人数。
   - 人数 = `joined` + 未过期的 `admitted`。满了返回 `PARLEY_FULL`。
   - 需要等候则写 `waiting` 并推送给主持人，否则写 `admitted`。
3. 事务提交后，Session 若是 `opening`，调 LiveKit `CreateRoom`，成功后改为 `active`。该调用可重复执行。
4. 签发 token，返回给客户端。
5. 客户端连上 LiveKit，webhook `participant_joined` 到达后改为 `joined`，写入 Presence。

第 3 步失败时返回 `PARLEY_MEDIA_UNAVAILABLE`，客户端重试 `Join` 即可继续。停在 `opening` 超过 2 分钟的 Session 由对账任务以 `failed` 结束。

### Token 内容

| 字段 | 值 |
| --- | --- |
| identity | 已验证成员 `u-<用户ID>` 或本场访客 `g-<随机ID>` |
| 房间 | Session 的随机房间名 |
| 有效期 | 10 分钟。只用于建立连接，连上后由 LiveKit 自动续发 |
| `canPublishSources` | 按角色和会议设置给出 |
| `canUpdateOwnMetadata` | **false** |
| 属性 | `role`，由服务端写入 |

`canUpdateOwnMetadata` 必须关闭，否则成员可以把自己的 `role` 改成主持人，骗过其他客户端的界面。因此举手也要经过 Parley 接口，由服务端写属性。

已登录成员的 identity 用用户 ID，所以同一用户在第二台设备入会时，前一台会被 LiveKit 断开。第一版接受这个行为，客户端要提示「已在其他设备入会」，且不要自动重连。

### 静音

- **静音某人**：调 `MutePublishedTrack`，对方可以自己再打开。
- **全员静音且不许自行打开**：从 `canPublishSources` 去掉麦克风。LiveKit 会移除已发布的麦克风流，恢复后客户端需要重新发布。
- **请求打开麦克风**：只发请求，由本人确认。不开启 LiveKit 的 `enable_remote_unmute`，任何人都不能远程打开别人的麦克风。

### 移出

1. 先在数据库标记 `removed`，此后 `Join` 一律拒绝。
2. 再调 `RemoveParticipant`。
3. LiveKit 必须开启 `token_revocation`，**它默认关闭**。不开的话，被移出的人能用手里的 token 重新连入。吊销保留时间默认 11 分 10 秒，长于 token 的 10 分钟，够用。

### 结束

主持人结束、超过最长时长或运营强制结束：先把 Session 改为 `ended`，再调 `DeleteRoom`。删除失败由对账任务重试。

全员离开后，LiveKit 在 `departure_timeout` 之后关闭房间并发来 `room_finished`，Parley 以 `empty` 结束该场。

## 7. 与 LiveKit 保持一致

LiveKit 的 webhook 有重试，但积压过多时会丢弃，也不保证顺序。因此 webhook 用来**及时**更新，对账用来**保证**正确。

当前后端的访客状态及实际接口见 [会中控制和席位回收](../README.md#会中控制和席位回收)：移出和离会先持久化 `removing` / `releasing`，媒体确认后才释放名额；禁麦是服务端撤去麦克风发布权限，不是让客户端自行静音。

**处理 webhook**

- 验证签名，签名不对直接拒绝。
- Presence 以 `participant_sid` 为主键写入，重复事件没有副作用。
- `left` 先于 `joined` 到达时，用事件自带的加入时间补一条完整记录；之后到的 `joined` 不会清掉 `left_at`。
- 房间事件核对房间是否属于未结束的 Session，否则忽略。

**对账**，每 30 秒一次，用数据库锁保证只有一个副本执行：

| 发现 | 处理 |
| --- | --- |
| 数据库在会，房间里没有 | 补 `left` |
| 房间里有，数据库没有 | 补 `joined`；已被移出的则再次移出 |
| Session 未结束，房间不存在超过 2 分钟 | 以 `failed` 结束 |
| Session 已结束，房间还在 | 删除房间 |
| 角色或发言权限不一致 | 按数据库重新下发 |

调用 LiveKit 失败时，本轮跳过该集群，**不能把「查不到」当成「没有人」**。

## 8. 客户端

`sail` 增加 `sail.parley`，提供会议接口和推送，保持纯 Dart。音视频放在新包 `sail_meet`，直接使用标准 WebRTC 绑定，不引入 LiveKit Flutter SDK；不开会议的应用不会引入 WebRTC。业务页面只通过 `sail_meet` 加入、离开、开关设备与展示画面，不持有 LiveKit 的 `Room`、`Track` 或连接 SID。

默认媒体设置：

| 项 | 设置 |
| --- | --- |
| 摄像头 | 默认关闭，720p，分档上传（simulcast） |
| 订阅 | 只订阅屏幕上可见的画面，开启 adaptive stream 和 dynacast |
| 画面布局 | 1 路大画面，每页最多 8 路小画面 |
| 音频 | Opus，开启静音不发包（DTX）和冗余编码（RED） |
| 屏幕共享 | 同时一人，优先清晰度，1080p、5 到 15 帧 |

**重连**：短时抖动由媒体客户端恢复。恢复失败后，客户端重新调用 `Join` 取新地址和 token，带抖动退避。被移出、会议结束、在其他设备入会这三种原因不重连。

各平台要注意：

- iOS 需要后台音频权限，屏幕共享需要 Broadcast Extension。
- Android 14 起，屏幕共享和后台通话要声明对应类型的前台服务。
- macOS 要引导用户授予屏幕录制权限。

## 9. 容量

### 带宽

按上面的布局估算，每人下行：

| 内容 | 码率 |
| --- | --- |
| 1 路大画面 | 1.5 Mbps |
| 8 路小画面 × 150 kbps | 1.2 Mbps |
| 合计 | 2.7 Mbps |

| 会议人数 | 出口带宽 | 每小时流量 |
| --- | --- | --- |
| 10 | 27 Mbps | 12 GB |
| 50 | 135 Mbps | 61 GB |
| 100 | 270 Mbps | 122 GB |

码率是假设值，音频和协议开销未计入，会让结果略高。上线前以实测为准。

### CPU

100 人会议的出口约每秒 4.6 万个包。官方在 16 核机器上测试 150 人全开视频，出口为每秒 76 万个包、CPU 占用 85%。两者相差一个数量级，所以**先到顶的是带宽，不是 CPU**。

### 机器

起步用 2 台 8 核 LiveKit 节点，互为备份。每台的公网带宽要能单独承载高峰，否则一台故障时另一台接不住。采购前确认云厂商**单个公网 IP 的带宽上限**，不够就需要更多节点，但单场会议仍受单个节点带宽限制。

节点选择按出口流量排序（`sort_by: bytespersec`），并用 `limit.bytes_per_sec` 设置单节点上限，避免大会议挤在一台。

## 10. 部署

### 进程

| 进程 | 部署方式 |
| --- | --- |
| parley | tug 部署，2 副本 |
| livekit-server | systemd，固定版本，独占机器 |
| Redis | 主从加哨兵，仅供 LiveKit |
| egress、scribe | 后续加入，与 LiveKit 分机器，避免抢 CPU |

### LiveKit 配置要点

```yaml
port: 7880                 # 置于负载均衡之后，TLS 在负载均衡终止
redis: { … }
rtc:
  tcp_port: 7881
  udp_port: 7882           # 单端口复用，防火墙只需开一个 UDP 端口
  node_ip: <本机公网 IP>    # 直接指定，不依赖 STUN
  stun_servers: [<国内可用的 STUN>]
turn:
  enabled: true
  domain: turn.example.com
  tls_port: 443            # 供只放行 443 的企业网络使用
room:
  auto_create: false       # 只有 Parley 能建房
token_revocation: { enabled: true }
node_selector: { kind: sysload, sort_by: bytespersec }
limit: { bytes_per_sec: <按带宽填写> }
webhook:
  api_key: <key>
  urls: [http://parley.internal:8080/hooks/livekit]
```

- **STUN 必须改。** 默认是 Twilio 和 Google 的地址，国内不可靠。
- **TURN 占用 443**，所以 WSS 入口要用另一个 IP 或另一台机器。

### 升级

LiveKit 收到 `SIGTERM` 后不再接新房间，等现有房间结束才退出。systemd 的 `TimeoutStopSec` 要大于最长会议时长，否则升级会掐断会议。逐台升级。

### 国内合规

以下几项需要由专业人士确认，这里只作提醒：

- 域名 ICP 备案。
- 对外经营多方通信可能需要增值电信业务许可。
- 录制和转写涉及个人信息，需要告知并取得同意。
- 面向公众的生成式 AI 功能可能需要备案。

## 11. 安全与配额

| 风险 | 措施 |
| --- | --- |
| 猜会议号 | 9 位随机号，默认带密码；按用户和 IP 限制失败次数 |
| 越权会控 | 每个操作在服务端按数据库中的角色判断，不信任客户端属性 |
| 应用间串数据 | 所有查询带 `app_id`；用其他应用的 ID 访问返回不存在 |
| LiveKit 密钥泄露 | 只存在于 Parley 和 LiveKit 的密钥文件；不进日志；支持新旧两把并存轮换 |
| 伪造 webhook | 校验签名，且只监听内网 |
| 媒体窃听 | 传输层由 WebRTC 加密。服务端能看到内容，录制和字幕依赖这一点 |

第一版不做端到端加密。开启后服务端无法录制和转写，与后续规划冲突，需要时可以做成会议级选项。

每个应用的配额：

| 配额 | 默认 |
| --- | --- |
| 单场人数 | 100，也是上限 |
| 同时进行的会议 | 20 |
| 单场时长 | 24 小时 |
| 每日参会分钟数 | 不限，可设置 |

人数由 Parley 判断。同时给 LiveKit 设 `max_participants = 100` 兜底，录制和 agent 类型的参与者不计入这个数字。

用户被 ward 删除后，从进行中的会议移出，并清除参会记录中的姓名。应用被删除后，结束其全部会议并删除数据。

## 12. 故障处理

| 故障 | 影响 | 恢复 |
| --- | --- | --- |
| Parley 全部停机 | 不能新入会和会控，已在会的不受影响 | 恢复后由对账补齐 |
| PostgreSQL 停机 | 同上 | 同上 |
| 一个 LiveKit 节点宕机 | 该节点上的会议中断 | 节点停止上报约 5 秒后视为不可用，客户端重新 `Join`，房间在另一节点重建。总时长待测，目标 15 秒内 |
| Redis 停机 | 不能新建房间和入会；进行中的会议是否受影响待测 | 哨兵切换 |
| NATS 停机 | 等候室推送延迟 | outbox 保留，恢复后补发；等候者的客户端每 5 秒查询一次兜底 |
| 整个机房故障 | 服务不可用 | 第一版不做跨机房容灾 |

## 13. 观测与测试

### 指标

- 入会成功率、`Join` 耗时。
- 从点击入会到听见声音的耗时，由客户端上报。
- 进行中的会议数、在会人数、对账修正次数。修正次数持续偏高说明 webhook 有问题。
- LiveKit 自带的 Prometheus 指标：丢包、抖动、出口流量、CPU。

客户端在离会时上报一次质量摘要：平均丢包、往返时延、重连次数、是否走 TURN。deck 的场次详情页展示，用来回答「为什么卡」。

### 测试

| 层次 | 内容 |
| --- | --- |
| 单元 | 角色和状态变化、人数计算 |
| 集成 | 真实 PostgreSQL 和 LiveKit：并发创建、并发抢最后一个名额、webhook 乱序和重复、对账 |
| 端到端 | Go SDK 充当参会者，验证收得到声音、移出后旧 token 无法再进、全员静音生效 |
| 压力 | `lk load-test` 模拟 100 人 |
| 弱网 | `tc netem` 加 5% 和 10% 丢包、200 ms 延迟 |
| 故障 | 会议中强杀 LiveKit 节点、Redis 和 Parley |

## 14. 里程碑

每个阶段达到验收标准才进入下一个。

### M1 能开会

第 3 到 13 节除录制以外的内容。先做后端和会控，再接 `sail_meet`，最后是 deck。

验收：

- 100 人会议短测，每人收 1 大 8 小；稳态平均 SFU CPU 低于配额的 50%，SFU 获报的下行丢包率低于 0.5%。以[已完成的 30 秒基线](load100/README.md)为对照，不要求 30 分钟长测。
- 5% 丢包下语音清晰可懂。
- 强杀节点后，客户端 15 秒内自动回到会议。
- 被移出者用旧 token 无法重连。
- 国内三大运营商和一个仅放行 443 的企业网络都能入会。

### M2 录制和会中聊天

**录制**改为独立的授权订阅和写盘进程，不再接入 LiveKit egress。合成录制需单独部署、限制并发，CPU 预算以新实现实测为准。

录制文件由录制进程直接写入 Parley 自己的 S3 存储桶，Parley 用 silo 签发下载地址。**不经过 crate**：crate 上传时必须预先给出文件的准确大小，而录制开始时并不知道。

录制时所有人都能看到提示，后加入者入会前就要告知。镜像需要确认带有中文字体，否则画面上的姓名会显示成方块（待测）。

**聊天**考虑用 lark 群承载，以便复用敏感词过滤和历史记录。但 lark 的后端接口目前只能建群和加人，不能移人和解散，需要先补上。

### M3 字幕和纪要

`scribe` 作为 agent 参与者进入房间，只订阅音频，逐人识别，因此天然知道是谁说的。

- **识别**：用国内厂商的流式语音识别。loom 的 `realtime` 是对话接口，不适合做字幕，需要新增识别适配。
- **成本**：只识别正在说话的人，不为静音的人付费。
- **纪要**：会后把带姓名的文字稿经 weir 交给 Qwen 生成。
- **部署**：Opus 解码依赖 cgo，所以 scribe 是独立程序，不影响 parley 保持纯 Go 二进制。

### M4 预约和周期会议

用 dial 计算重复规则，用 bell 发送提醒。要让离线的国内安卓手机收到提醒，还需要在 beam 增加华为、荣耀、小米、OPPO、vivo 的推送通道，并让 ward 能保存这些通道的 token。

## 15. 待决定

| 问题 | 目前的假设 | 若不成立 |
| --- | --- | --- |
| 部署在哪家云、哪个地区？ | 未定 | 影响带宽计费方式和单 IP 上限 |
| 服务名用 `parley` 吗？ | 是 | 改名要趁写代码之前 |

对外多应用和访客是已确认需求，不待后续决定。

## 16. 完整移除 LiveKit

**决策：LiveKit 是现有实现和迁移期间的对照，不是长期支持的引擎。** 目标是在干净环境中，无需 LiveKit 的源码、SDK、协议、镜像、服务、密钥或 Cloud 账号，就能构建、运行、测试并运维 Parley。历史基线和迁移记录保留，不把删掉文档里的名字当成验收。以下为迁移计划；P1 的浏览器双人语音已在独立原生环境跑通，见[实现与验证](native-audio.md)。P2 的浏览器禁麦、移出和断线换票重连已在同一双人环境验证；移动端、逐连接事件及公网质量尚未验收。

### 16.1 要换掉什么

| 位置 | 当前依赖 | 替代方式 |
| --- | --- | --- |
| 后端 | `cmd/parley` 唯一装配 `internal/media/livekit`；由它建房、签票、执行会控、读快照、验证 webhook | 保留 `meeting.Media` 五个操作和 Parley 业务 API；新增原生媒体节点 `parley-rtc` 和薄控制客户端。媒体节点不读写会议业务表 |
| 客户端 | `sail_meet` 仍是设计中的包；当前工作区的 `sail` 未发现 LiveKit 接入 | 不先接 LiveKit Flutter SDK。浏览器直接用 `RTCPeerConnection`，Flutter 通过标准 WebRTC 绑定实现同一版 Parley 信令 |
| 测试 | `test/integration` 对 LiveKit 信令、票据、webhook 做断言；脚本起 LiveKit 容器。`test/load100` 是独立 Go 模块，SDK 还将 Pion WebRTC、ICE 指向 LiveKit fork | 分离业务不变量和旧供应商专测；用上游 Pion 客户端重写媒体驱动，保留相同视频素材、订阅布局和计量口径。两个 Go 模块分别清依赖 |
| 部署及后续功能 | `PARLEY_LIVEKIT_*`、`/hooks/livekit`、RoomService、内置 TURN；旧设计还计划使用 egress 和 LiveKit agent 参与者 | 用原生节点的管理接口、存在事件和独立 coturn。录制、字幕后续作为授权订阅者接入，不为尚未交付的功能继续建设 LiveKit 依赖 |

### 16.2 目标架构与职责

- **Parley 控制面**：继续管租户、等候室、主持权、100 席配额、禁麦意图和用量。邀请和审批接口不变；入会响应保留 `url`、`token`、`role`，增加明确的信令版本。字段相同不代表旧 SDK 能连新节点。
- **`parley-rtc` 媒体面**：独立 Go 进程，使用**上游 Pion** 做单房间单节点 SFU；不 fork LiveKit，也不复刻其信令。客户端与节点通过 WSS 交换加入、SDP、ICE、发布/订阅及重连消息；音视频走 WebRTC，不经过业务 HTTP、PostgreSQL 或 NATS。复用成熟的 ICE、DTLS-SRTP 和编解码实现。公网 UDP 为主，企业网络用国内部署的 TURN/TLS 兜底。
- **控制面与节点的约定**：管理通道做服务身份校验，按场次幂等建房、关房和更新权限。短期入会票绑定场次、身份和授权版本；节点校验当前授权，移出要断开现存连接并使旧票不能重入，禁麦要阻止已经发布及重连后的麦克风流。节点确认前数据库不释放席位。进出事件带连接 ID，周期快照补漏；超时不是空房。节点重启后先从控制面恢复有效权限，再准入，不依赖只存在内存里的吊销记录。
- **部署粒度**：第一版只做一个国内区域；一场固定在一个节点，多场通过增加节点扩容。不做跨节点级联。后续故障切换用新的房间代次隔离旧节点，客户端重新取票；不承诺媒体流无缝迁移。

### 16.3 交付顺序（每步有可运行的出口）

| 阶段 | 实际交付 | 进入下一步的条件 |
| --- | --- | --- |
| P0 冻结行为 | 把现有访客、会控、退席、对账语义写成不依赖供应商 SDK 的测试。定义 v1 信令、票据和快照格式；盘点外部应用是否已有使用旧票和 SDK 的客户端 | 对照实现继续通过测试；明确旧客户端是否需要兼容窗口 |
| P1 打通双人语音 | `cmd/parley-rtc`、控制面接入和最小浏览器验证页。主持人和免注册访客经**现有**建会/审批流程取得新票，双方真正发布、收到 Opus 音频 | 不启动 LiveKit 就能通话；验证直连与强制 TURN 两条路径。只有信令连接、没有收到音频包不算完成 |
| P2 补齐会议语义和终端 | 实现房间快照、带连接 ID 的进出事件、个人/全场禁麦、移出、离会和断线回收；将相同协议接到 `sail_meet` | 两个租户不能互控；移出后旧票被拒；禁麦跨重连生效、解禁不远程开麦；未确认移出不退席；事件重复、乱序、遗漏及节点宕机后均能对账。浏览器与移动真机互通 |
| P3 群视频及弱网 | 上下行音视频、屏幕共享、分层发布与按可见画面订阅。处理带宽估计、关键帧请求、重传和质量降档；不是仅把每个 RTP 包复制给所有人 | 用新驱动在同等资源下通过 100 人短测；另测共享切换、音画同步、移动网络切换和企业网 TURN。在国内三网实测首音、恢复时间和质量，不用本机结果替代 |
| P4 切流后删除 | 新建场次全部用原生节点。按下节处理存量场次与客户端；切换监控、故障手册、CI 和部署模板后，删除旧适配器、测试驱动和运行资源 | 从干净机器按正式文档部署，仅使用新栈通过入会、会控、故障和百人回归；依赖审计通过，旧入口、旧凭据全部停用 |

**百人基准不要换口径。** [已有 30 秒实测](load100/baseline-20261228.json)是 1 位主持人 + 99 位访客，11 人发布视频，100 人各收 1 大 8 小，共 900 条有效订阅，净载荷约 262 Mbps。新实现要求第 101 席被拒、每个采样窗 900 条都有媒体、无断连、净载荷至少 243 Mbps、SFU 平均 CPU 低于 2 核配额的 50%、获报下行丢包低于 0.5%。沿用[原口径](load100/README.md)；CPU 来源或计量方法不一致须单列。只做短测，不恢复 30 分钟长测。这不等于 100 人同时发视频或生产容量承诺。

### 16.4 切换、回退和退出条件

1. **先查是否有真实旧客户端和在途会议。** 本地仓库只能证明当前代码，不能证明线上没有用户。若尚未对外部署，用隔离的新环境完成 P1–P3，验收后直接切默认实现，不做双引擎路由表。
2. **若有存量，按整场迁移。** 只在过渡期给 Session 持久化引擎、节点和协议版本；历史行按旧引擎解释。新客户端白名单先开新场，其他新场在明确的兼容窗口内仍可用旧栈。取票、重连、会控和对账始终回到原绑定；不让参会者在同一场里落到不同引擎。切流失败就暂停新场分配，必要时显式重开，绝不把进行中的会议静默换协议。
3. **最终下线，不保留隐藏 fallback。** 确认无旧场、旧客户端已升级或结束支持，历史记录能独立查询。备份并核对场次和用量，再停旧集群、撤销旧密钥。移除旧 webhook、环境变量、镜像、专用 Redis 配置和代码；不动其他服务共享的基础设施。此后回退靠上一版原生节点，不再依赖 LiveKit。
4. **机器可验的完成标准。** 在根模块和 `test/load100` 各以 `GOWORK=off` 检查 `go list -m -json all`（含 `Replace` 目标）和 `go list -deps -test ./...`，不得出现 LiveKit 模块或其 Pion/ICE fork；检查移动端锁文件、构建产物、CI 镜像和部署清单。仅用新信令重新运行真实媒体集成测试及百人短测。旧报告可读，但不能是测试的运行依赖。

## 附录：初版选型记录（非最终依赖）

| 决定 | 没选的方案 | 理由 |
| --- | --- | --- |
| 自部署 LiveKit | LiveKit Cloud | 用户在国内，跨境质量不可控 |
| 自部署 LiveKit | 声网、腾讯 TRTC | 音视频流由自己掌握，便于接字幕和 agent。代价是自己承担弱网质量和运维 |
| 一场会议一个房间 | 拆成多个房间互相转发 | 已用原型验证音频转发可行，但 100 人用不上。`sessions.cluster` 和不外露的房间名为以后保留了余地 |
| Parley 签 token | 客户端直接向 LiveKit 申请 | LiveKit 不认识业务权限 |
| webhook 加定时对账 | 只用 webhook | webhook 可能丢失和乱序 |
