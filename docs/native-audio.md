# parley-rtc：双人语音试点

这是独立环境的 P1，不是现有百人会议的原地升级。用**单独的数据库和监听地址**启动：`PARLEY_MEDIA=native` 作用于整个控制面实例，而不是按场次路由。原有实例和会议不要切换这个变量。

## 一条命令验证

从 Parley 根目录执行 `./test/native/run.sh`。需要 Go、Docker、本机 Chromium（必要时设置 `PARLEY_TEST_CHROME=/path/to/chrome`）。脚本只起一次性 PostgreSQL；用上游 Pion 构建并运行两个 Go 二进制，检查其包依赖不含 LiveKit，无需 Redis、LiveKit 服务、SDK 或密钥。旧适配器仍在仓库，不能把试点通过理解为全仓依赖已经删除。

测试实际经过建会 → 主持人取票 → 来宾兑换邀请 → 等候 → 放行 → 取票。两个隔离的无头浏览器分别发送 440 Hz 和 880 Hz 合成测试音；在接收端解码后识别**对方**的频率，并核对入站 RTP、Opus codec 和选中的 ICE 路径。直连和双方 `relay`-only（临时本机 TURN/UDP）各运行一次；不读取真实麦克风、不播放到扬声器。在通话中禁麦后，即使发送端继续推音频，接收端的 RTP 计数也不再增长。测试随后切断访客的信令，验证自动换票、主持人的连接不变、禁麦在新连接仍有效；解禁并由访客开麦后，主持人重新解码到对方测试音。最后验证移出后未使用的旧票不能再入会、会议结束时停止重连并清理媒体房间。

## 用麦克风手试

1. 准备专用 PostgreSQL 数据库。在两个终端使用同一份以下环境配置（密钥生成一次，两进程共用）：

   ```sh
   export GOWORK=off CGO_ENABLED=0 PARLEY_MEDIA=native
   export PARLEY_DATABASE_URL='postgres://…'
   export PARLEY_RTC_KEY="$(openssl rand -hex 32)"
   export PARLEY_RTC_ADMIN_URL=http://127.0.0.1:7881
   export PARLEY_RTC_PUBLIC_URL=ws://127.0.0.1:7880/rtc/v1
   ```

2. 一个终端执行 `go run ./cmd/parley-rtc`。另一个终端执行：

   ```sh
   go run -tags parley_native ./cmd/parley migrate
   go run -tags parley_native ./cmd/parley app-create audio-demo
   go run -tags parley_native ./cmd/parley serve
   ```

   保存 `app-create` 单次输出的应用密钥到业务后端，**不要填到网页里**。节点默认将演示页和信令绑定到 `127.0.0.1:7880`，管理 API 绑定到 `127.0.0.1:7881`，Parley 业务 API 默认是 `127.0.0.1:8080`。只有两个服务之间使用 `PARLEY_RTC_KEY`。

3. 按 [README 的建会和审批接口](../README.md#从创建到入会)创建 `capacity: 2` 的会议（原生模式默认也是 2），通过 `host-ticket` 和 `guest/ticket` 各领取一张票。返回包含 `protocol: "parley-rtc.v1"`、`url`、`token` 和 `role`。用两个浏览器窗口打开 `http://127.0.0.1:7880/`，分别粘贴各自的 **token**，点击「加入」。可勾选测试音来避免同一台机器抢麦克风；用真实麦克风时建议佩戴耳机。页面的「离开」断开媒体；若要主动归还业务席位，再调用 `/v1/guest/leave`。

## 会中控制与重连

沿用业务后端的[会控接口](../README.md#会中控制和席位回收)。个人或全场禁麦任一生效，节点就停止转发该访客的上行音频，但不影响听别人；节点确认后才清除 `mediaPending`。浏览器会同步禁麦状态，解除限制不会主动开启采集轨道，须本人点击「打开我的麦克风」。移出令该访客的待用票失效，并通知当前连接退出；会议结束和同身份被新设备替代也有各自的终止原因。

**自动重连必须能从业务后端重新领票**，不能仅靠粘贴过的一次性 token。应用可这样连接：

```js
import {joinVoice, ticketRefresher} from './voice.js';
const call = await joinVoice({
  ...ticket, stream, onTrack, onState, onPermission,
  refreshTicket: ticketRefresher('/my-session/rtc-ticket'),
});
// 本人操作；服务器禁麦时返回 false。
call.setMicrophone(true);
// 主动关闭，不再重连；归还业务席位另调 leave。
call.close();
```

`/my-session/rtc-ticket` 是**接入应用实现的同源 POST 路径**，不是媒体节点自带接口。它校验浏览器已有身份，再转发 Parley 的真实领票响应（包括状态码）；主持人的应用 key 只在后端。访客也可在同源反代下用 `ticketRefresher('/v1/guest/ticket', guestCredential)`。演示页可以填已配置的同源续票路径；留空时断线须手动取票。不要把凭证放到 URL 或日志里。

WebSocket 丢失、WebRTC 失败或持续断连会销毁旧连接，以带抖动的退避申请新票（每次故障最多 6 次重试）。`syncing` 暂等，`waiting` 回到等候，401/403/404/410 停止；主动关闭可取消尚在进行的重连。收到 `removed`、`ended`、`replaced` 通知也不重试。断网时可能收不到终止通知，是否能重入始终以业务后端重新授权为准。恢复时新连接 ID 会改变，不保证断线期间无丢音。

## v1 线路和边界

- 端到节点各一条 WebRTC PeerConnection、一条双向 Opus 音轨。节点只在同一场的两人之间转发编码后的 RTP，不混音、不解码、不将自己的声音回传。媒体包不经过 Parley HTTP 或数据库。
- 信令使用 WebSocket `/rtc/v1`。客户端完成 ICE 收集后发 `{"type":"offer","token":"…","sdp":"…"}`，节点返回 `{"type":"answer","sdp":"…","microphone":true}`。后续 `permissions` 消息携带当前 `microphone` 权限，`leave` 消息携带终止原因。票只用一次，最长 90 秒，绑定场次和身份；不放在 URL 中。每次重连都重新取票并换一条 PC，不做 trickle ICE 或旧票续期。
- 控制面沿用 `meeting.Media`。私有管理接口进行带密钥的服务认证，公网监听不注册管理路由。节点在媒体转发时检查麦克风权限，移出、结束和更改权限会使对应未使用票失效。节点重启丢弃内存房间、连接和票；旧票不会因重启而重新有效。当前只靠快照对账，没有逐连接事件推送或精确计费。
- `PARLEY_RTC_LISTEN`、`PARLEY_RTC_ADMIN_LISTEN` 可改监听地址。节点按 `PARLEY_RTC_PUBLIC_URL` 匹配浏览器 Origin；v1 验证页与信令同源。本地外部署前需要 HTTPS/WSS、隔离的管理通道、可达的 UDP 候选和正式 TURN 凭证下发。浏览器模块 `joinVoice` 可接收标准 `RTCConfiguration`，本地手试页默认直连。**本机 TURN/UDP 通过不代表已验证企业网 TURN/TLS、国内三网或移动端。**
- 本轮没有实现群通话、视频、屏幕共享、录制或节点切换，也不运行 100 人压测。
