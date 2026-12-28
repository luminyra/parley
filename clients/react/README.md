# @luminyra/parley-react

[Parley](https://github.com/luminyra/parley) 原生双人语音（`parley-rtc.v1`）的 React 组件，Web 和 Electron 共用。需要[以原生模式部署的 Parley](https://github.com/luminyra/parley/blob/main/docs/native-audio.md) 和自己的业务后端。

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
| `@luminyra/parley-react` | 页面 | `VoiceCall`、`useVoiceCall`、`ticketRefresher` |
| `@luminyra/parley-react/styles.css` | 页面 | `VoiceCall` 的样式 |
| `@luminyra/parley-react/electron` | Electron 主进程 | 麦克风权限和信令连接 |

0.x 期间，次版本号变化可能不兼容。

## 接入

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

节点只接受与信令同源的网页，所以要把 `/rtc/v1` 反代到页面的域名下，`PARLEY_RTC_PUBLIC_URL` 也填这个地址。

自己画界面时用 `useVoiceCall`。文案有 `zh`、`en`、`ja`，用 `strings` 改单条；颜色用 `--parley-*` 变量改，见[样式文件](https://github.com/luminyra/parley/blob/main/clients/react/src/styles.css)开头。

## 行为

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

## Electron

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

在仓库的 `clients/react` 里运行。需要 Node 22、pnpm、Go、Docker；端到端测试还需要本机 Chrome。协议实现是 `internal/rtc/voice.js`，构建时打进产物，这里没有第二份。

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

已验证的都在 macOS 上，用 Chromium 的模拟麦克风：

- 本机 Chrome 159 与 Electron 45.8.2、30.0.0 双向通话。
- Electron 30.0.0、32.0.0、36.0.0、45.8.2 的麦克风权限判断和信令连接，系统授权框由测试替身代替。

未验证：

- 最低浏览器版本。按用到的接口推算是 Chrome 123、Safari 17.5、Firefox 124，这些版本都没有运行过；Safari 和 Firefox 的其他版本也没有。
- 真机，包括手机浏览器、真实麦克风和扬声器。
- macOS 系统授权框、签名后的安装包、Windows 和 Linux。
- 公网 TURN。
