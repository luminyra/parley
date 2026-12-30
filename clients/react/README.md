# @luminyra/parley-react

[Parley](https://github.com/luminyra/parley) 的原生 Web 和 Electron 客户端。`MeetingCall` 接入受管多人会议（`parley-rtc.v2`），`VoiceCall` 接入[双人语音](https://github.com/luminyra/parley/blob/main/docs/native-audio.md)（`parley-rtc.v1`）。两种协议均通过业务后端获取个人入会票。

## 安装

还没有发布到 npm。先在 Parley 仓库里打包（需要 Node 22 和 pnpm）：

```sh
cd clients/react
pnpm install
pnpm pack          # 生成 luminyra-parley-react-0.1.0.tgz
```

再到你的工程里安装这个文件：

```sh
npm install /path/to/parley/clients/react/luminyra-parley-react-0.1.0.tgz
```

发布后才能从 npm 安装：

```sh
npm install @luminyra/parley-react
```

- React 19。包只有 ES 模块，类型随包提供。
- 页面须是 HTTPS 或本机地址。
- 只有用 `@luminyra/parley-react/electron` 时才需要 Electron。

浏览器和 Electron 的测试范围见[已验证和未验证](#已验证和未验证)。

| 入口 | 用在 | 内容 |
|---|---|---|
| `@luminyra/parley-react` | 页面 | `MeetingCall`、`joinMeeting`、`VoiceCall`、`useVoiceCall`、`ticketRefresher` |
| `@luminyra/parley-react/styles.css` | 页面 | `VoiceCall` 的样式 |
| `@luminyra/parley-react/electron` | Electron 主进程 | 会议窗口权限、屏幕选择器、信令连接及 v1 麦克风授权 |

0.x 期间，次版本号变化可能不兼容。

## 受管多人会议 v2

业务后端先确认成员可加入对应会议，再请求 Parley 的 `POST /v1/backend/sessions/{sid}/member-ticket`。后端密钥不得进入浏览器或 Electron 发行包。新票应有 `protocol: 'parley-rtc.v2'`、`url` 和一次性 `token`。可将 `/rtc/v2` 反代到页面同源，或把受信页面的完整 Origin 加入节点的 `PARLEY_RTC_BROWSER_ORIGINS`。公网使用 HTTPS/WSS。RTC 节点的 `/meeting` 是无框架演示，`/meeting.js` 是同一份 SDK。

```tsx
import { MeetingCall, ticketRefresher } from '@luminyra/parley-react'

<MeetingCall key={sessionId} title="项目评审" mediaKind="video"
  getTicket={ticketRefresher('/api/meetings/' + sessionId + '/my-ticket')}
  ice={{ iceServers: turnServers }}
  onLeave={() => leaveMeeting(sessionId)} />
```

默认只入会和订阅。本人点按钮才采集麦克风、摄像头或屏幕。设置 `mediaKind="audio"` 可隐藏视频发布控件，服务端仍须独立执行媒体权限。组件按成员身份、连接及轨道展示，浏览器阻止自动播放时可点音频控件。屏幕共享只发送视频。关麦、主持人执行一次性静音、停止共享、离会和卸载都会释放对应设备。信令短暂中断时，SDK 在 20 秒内恢复原连接，已开启的设备和共享不受影响。恢复不了时须向业务后端领取新票，设备和共享保持关闭，直到本人再次开启。

自定义界面可调用 `await joinMeeting({ticket, refreshTicket, ice, signal, onParticipants, onState, onLocalTrack, onTrack, onError})`。返回的连接支持 `setSource('microphone' | 'camera' | 'screen', enabled)`、`setSubscription(trackId, enabled)` 和 `close()`。每个远端轨变化包含 `identity`、`id`、`source` 和 `stream`，后者变为 `null` 时移除媒体元素。大会议可设 `autoSubscribe: false`，根据 `onParticipants` 提供的轨道列表按需订阅。信令断开期间，可调整上次成员目录中远端轨的订阅。恢复原连接期间 `onState` 依次给出 `reconnecting` 和 `connected`，成员目录和各条流保持不变，`onDiagnostic` 的 `reconnected` 事件带 `resumed: true`。改用新票以同一身份重连后，仍在发布的轨会按最新选择恢复。若新票对应另一身份，旧选择清空，并按该连接的默认订阅模式处理新目录。发布者停发后再发布会获得新的轨道 ID。

信令在线时，某条订阅连接进入 disconnected 状态后有 6 秒自行恢复。持续断开、连接失败或节点报告传输超时，SDK 会单独重订该轨，按指数退避最多重试 4 次。转为稳定连接 10 秒后重置次数。取消订阅、发布者停止该轨或离会会撤销待执行的重试。次数耗尽或遇到不可重试错误时，业务通过 `onError` 收到带 `trackId` 的错误，可调用 `setSubscription(trackId, true)` 再试。协议当前使用 Opus 和 VP8，每路源独占一个 PeerConnection，不提供系统音频或业务数据通道。

支持分层的节点会在入会时声明 `videoLayers: true`。浏览器在开始采集时检查摄像头或屏幕尺寸，长边至少 480 且短边至少 270 像素时尝试发布两个 VP8 编码。高清使用原始尺寸，低清的宽和高各为一半。低清最高 10 帧/秒，码率上限随采集尺寸变化，640×360 采集时为 76.8 kbps。尺寸更小或未知时直接发布原尺寸单层。旧节点和无法生成双层 offer 的浏览器也按单层发布，回退时复用同一次采集。成员目录的 `track.layers` 表示节点已收到的层。网络拥塞时浏览器可能暂停高清编码，即使这条轨曾公布高清层。

远端视频公布两层后，组件和节点演示页提供自动、高清和低清三种选择。自定义界面可调用 `connection.setVideoLayer(trackId, 'auto' | 'low' | 'high')`。`getVideoLayerPreference(trackId)` 返回用户选择，默认 `auto`。`getVideoLayer(trackId)` 返回节点最近确认的实际层。尚无应答时返回手选层或默认高清。未订阅时可先选层，之后调用 `setSubscription(trackId, true)`。同一身份重连时保留仍在发布的轨道偏好。换身份或原轨停止发布后清空。

自动模式优先高清。节点起初仅收到低清时先显示低清，高清可用后再切到高清。双层可用时，SDK 每秒读取一次本轨接收统计。连续两窗丢包率达到 8%，或者摄像头持续无解码进展（包括已出首帧后仍在收包的情况），或视频统计显示冻结，SDK 就将该轨切到低清。静态共享屏幕无帧、无包本身不会触发降档。低清连续 8 个窗口有解码且无上述损伤后尝试高清。探高失败后，下次等待延长为 16、32 个健康窗口，高清稳定 8 窗后复位。手选高清或低清时停止自动切换，取消订阅、退会或断线时停止统计。实际网络和设备条件决定各层是否能持续产出视频。

若节点和订阅均确认支持连接复用，自动或手动切层都会保留原来的 PeerConnection、远端轨道及已绑定的播放器。收到目标层关键帧前，节点继续转发原层。旧节点、节点拒绝或 5 秒内未收到匹配回执时，SDK 仅重建该轨订阅。业务如需测量决策耗时，可在 `onDiagnostic` 中记录 `layer-switch` 事件与目标尺寸首次呈现的时间。

### Electron 多人窗口

在主进程创建每个窗口独享的内存 partition，窗口加载前安装权限处理。示例默认加载与信令同源的 HTTPS 页面。

```ts
import { randomUUID } from 'node:crypto'
import { BrowserWindow, session } from 'electron'
import { guardMeetingWindow } from '@luminyra/parley-react/electron'

const origin = 'https://meet.example.com'
const rtcSession = session.fromPartition('parley-meeting-' + randomUUID())
const window = new BrowserWindow({ webPreferences: {
  session: rtcSession, sandbox: true, contextIsolation: true, nodeIntegration: false,
} })
await guardMeetingWindow(window, { origin, onScreenError: e => console.warn(e.message) })
await window.loadURL(origin + '/meeting')
```

只在该窗口加载受信会议页面，CSP 建议设置 `frame-src 'none'`。该分区会独占权限处理、`onBeforeRequest` 与桌面捕获处理器。使用安全注册的 `app://` 页面时，为此 partition 注册协议，并调用 `connectAsNativeClient(rtcSession, 'wss://meet.example.com/rtc/v2')`。需要在应用签名与系统权限中允许麦克风、摄像头和录屏，macOS 配置 `NSMicrophoneUsageDescription`、`NSCameraUsageDescription` 和所需 entitlements。

运行环境支持时由操作系统直接展示屏幕选择器（Electron 当前文档列为 macOS 15+ 实验能力）。其余环境由主进程列出系统可捕获的窗口和屏幕，让用户在原生菜单选择；取消、权限被拒或没有来源均不发起共享。渲染进程不接收桌面来源清单，也不需要 Node 或 IPC 捕获权限。

## 双人语音 v1 接入

```tsx
import { ticketRefresher, VoiceCall } from '@luminyra/parley-react'
import '@luminyra/parley-react/styles.css'

// post 是你自己的请求函数
<VoiceCall
  key={sessionId}
  title="项目评审"
  peerName="陈意"
  getTicket={ticketRefresher('/my-session/rtc-ticket')}
  onLeave={() => post('/my-session/leave')} // 访客：归还业务席位
  onEnd={() => post('/my-session/end')}     // 只给主持人传
/>
```

`getTicket` 在首次入会、等候放行和每次重连时都会被调用，要返回业务后端刚从 Parley 领到的响应。票只能用一次，不要缓存。

- 同源接口用 `ticketRefresher(path, credential?)`，后端须原样转发 Parley 的状态码。
- 其他情况自己写 `async ({ signal }) => 响应`。不能再入会时抛出带 `reason` 的错误：`removed`、`ended`、`replaced` 或 `unauthorized`。其他错误会重试。
- 信令地址在票的 `url` 里，只接受 `wss://`，本机联调可用 `ws://`。TURN 用 `ice` 传标准的 `RTCConfiguration`。
- **应用密钥只放业务后端**，不要传给组件或写进 Electron 包。

浏览器默认须与信令同源。将 `/rtc/v1` 反代到页面域名并对应设置 `PARLEY_RTC_PUBLIC_URL`，或将跨域页面的完整 Origin 加入节点的 `PARLEY_RTC_BROWSER_ORIGINS`。

自己画界面时用 `useVoiceCall`。文案有 `zh`、`en`、`ja`，用 `strings` 改单条；颜色用 `--parley-*` 变量改，见[样式文件](https://github.com/luminyra/parley/blob/main/clients/react/src/styles.css)开头。

## 双人语音 v1 行为

| 情况 | 表现 |
|---|---|
| 入会 | 默认静音，点「解除静音」才申请麦克风；没有授权也能听 |
| 静音 | 立刻释放麦克风设备 |
| 个人或全场禁麦 | 立刻停止采集。解除后只给提示，须本人重新开麦 |
| 断线 | 重新领票重连，保留断线前本人的开麦状态 |
| 被移出、会议结束、登录失效 | 终态，不重连，也没有「重新加入」 |
| 在其他设备加入 | 终态，本人可以点「重新加入」换回来 |
| 点「离开会议」 | 断开媒体并调用 `onLeave` |
| 关页面、卸载组件 | 只断开媒体，不调用 `onLeave` |

协议没有告知对方是否在场或静音，所以对方一栏只按是否收到音频包显示「暂无声音」。

## 双人语音 v1 的 Electron 接入

页面用同一个组件。主进程加两处，见[完整例子](https://github.com/luminyra/parley/blob/main/clients/react/demo/electron/main.ts)：

```ts
import { connectAsNativeClient, guardMicrophone } from '@luminyra/parley-react/electron'

guardMicrophone(session.defaultSession, { origin: 'app://my-app', systemPreferences })
connectAsNativeClient(session.defaultSession, 'wss://rtc.example.com/rtc/v1')
```

- `guardMicrophone` 只放行自己页面的麦克风，会替换已有的权限处理函数。应用还要别的权限时，在自己的处理函数里调用 `microphonePermissions`。
- `connectAsNativeClient` 对这一个地址去掉 `Origin`，否则节点会拒绝 `app://` 页面。它占用 session 唯一的 `onBeforeSendHeaders`，已有时要自己合并。
- macOS 打包要写 `NSMicrophoneUsageDescription`，签名加 `com.apple.security.device.audio-input`。
- CSP 的 `connect-src` 要包含信令地址。

## 开发

在仓库的 `clients/react` 里运行。需要 Node 22、pnpm、Go、Docker；端到端测试还需要本机 Chrome，装在别处时用 `PARLEY_TEST_CHROME` 指定可执行文件。协议实现是 `internal/rtc/voice.js`，构建时打进产物，这里没有第二份。

```sh
pnpm install
pnpm demo          # http://127.0.0.1:7890，新建会议后在两个窗口打开，请戴耳机
PARLEY_DEMO_ENTRY='#guest=…' pnpm demo:electron   # 用访客链接 # 后面的部分

pnpm typecheck
pnpm test          # 组件和状态，媒体与网络是假的
pnpm test:e2e      # 真实 Parley 和节点，Chrome、Electron 实际收发 Opus
pnpm test:package  # 发布前跑：打包后装进仓库外的空工程，再跑一遍端到端测试
pnpm pack          # 构建并打出 tgz，可直接 npm install 这个文件
```

演示会起一次性 PostgreSQL、`parley` 和 `parley-rtc`，退出时全部删除。

## 已验证和未验证

100 席成员名单更新的组件基准可用以下命令复测。它在 happy-dom 中连续更新名单 40 次，只有一名成员开始或停止共享屏幕。回归断言检查画质控件的实际渲染次数，耗时仅供本机比较。

```sh
PARLEY_RENDER_BENCH=1 pnpm exec vitest run test/meeting-call.test.tsx -t '100-seat' --silent=false --reporter=verbose
```

v2 的组件、订阅状态与分层兼容性由单测覆盖。仓库的 test/native 另含 Chromium 模拟设备的媒体互通测试。系统选择器、真实设备和公网环境仍需单独验收。

已验证的 v1 项目都在 macOS 上，用 Chromium 的模拟麦克风：

- 本机 Chrome 159 与 Electron 45.8.2、30.0.0 双向通话。
- Electron 30.0.0、32.0.0、36.0.0、45.8.2 的麦克风权限判断和信令连接，系统授权框由测试替身代替。

未验证：

- 最低浏览器版本。按用到的接口推算是 Chrome 123、Safari 17.5、Firefox 124，这些版本都没有运行过；Safari 和 Firefox 的其他版本也没有。
- 真机，包括手机浏览器、真实麦克风和扬声器。
- macOS 系统授权框、签名后的安装包、Windows 和 Linux。
- 公网 TURN。

## 按可见成员订阅

入会时设置 `autoSubscribe = false`。成员列表或可见范围变化后，把完整成员列表、本人 identity、可见成员的 identity 集合和上次已应用的轨道 ID 集合传入 `planMeetingSubscriptions`。始终保留远端音频和屏幕共享，只接收可见成员的摄像头。用 `setSubscription(id, enabled)` 先执行 `unsubscribe`，再执行 `subscribe`。成功后保存 `desired`，切换会议或身份时清空。此方法只计算变化，不申请设备权限。

从 `@luminyra/parley-react/media` 导入 `watchMediaDevices(onChange, onError, signal?)`，订阅初始设备列表和热插拔。卸载时调用返回的函数或中止 signal。`await setAudioOutput(audio, deviceId)` 返回 false 表示只能使用系统输出，权限拒绝会抛出异常，省略设备 ID 可切回默认输出。
