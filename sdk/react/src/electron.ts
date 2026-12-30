// Electron 主进程用。渲染进程直接用同一个 VoiceCall。
import type { Session, SystemPreferences } from 'electron'

export interface MicrophoneGuardOptions {
  /** 自己页面的来源，例如 `app://my-app`。 */
  origin: string
  /** 传 Electron 的 systemPreferences，macOS 上由它弹系统授权框。 */
  systemPreferences: Pick<SystemPreferences, 'askForMediaAccess'>
  platform?: NodeJS.Platform
}

type Check = NonNullable<Parameters<Session['setPermissionCheckHandler']>[0]>
type Request = NonNullable<Parameters<Session['setPermissionRequestHandler']>[0]>

/** 自定义协议的 URL.origin 是 "null"，只能拼出来比。 */
function same(url: string | undefined, origin: string) {
  const parsed = url && URL.canParse(url) ? new URL(url) : null
  return parsed !== null && `${parsed.protocol}//${parsed.host}` === origin
}

/**
 * 只判断麦克风，其他权限一律 false。应用已有自己的处理函数时，在里面调这两个；
 * 没有的话用 guardMicrophone 直接装上。
 */
export function microphonePermissions(options: MicrophoneGuardOptions): {
  check: Check
  request: Request
} {
  const { origin, systemPreferences, platform = process.platform } = options
  return {
    check: (_contents, permission, requesting, details) =>
      permission === 'media' && details.mediaType === 'audio' && same(requesting, origin),
    request: (contents, permission, done, details) => {
      const kinds = 'mediaTypes' in details ? (details.mediaTypes ?? []) : []
      if (
        permission !== 'media' ||
        kinds.length !== 1 ||
        kinds[0] !== 'audio' ||
        !details.isMainFrame ||
        !same(details.requestingUrl, origin) ||
        !same(contents.getURL(), origin)
      )
        return done(false)
      if (platform !== 'darwin') return done(true)
      systemPreferences.askForMediaAccess('microphone').then(done, () => done(false))
    },
  }
}

/** 会替换这个 session 上已有的两个权限处理函数。 */
export function guardMicrophone(session: Session, options: MicrophoneGuardOptions): void {
  const { check, request } = microphonePermissions(options)
  session.setPermissionCheckHandler(check)
  session.setPermissionRequestHandler(request)
}

/**
 * 节点只接受与自己同源的浏览器页面，或不带 Origin 的原生客户端。`app://` 页面两样都不是，
 * 所以对这一个信令地址去掉 Origin，按原生客户端连接；入会仍然要票。
 * Electron 每个 session 只有一个 onBeforeSendHeaders，应用已经占用时要自己合并。
 */
export function connectAsNativeClient(session: Session, signalUrl: string): void {
  session.webRequest.onBeforeSendHeaders({ urls: [signalUrl] }, (details, done) => {
    const requestHeaders = { ...details.requestHeaders }
    for (const name of Object.keys(requestHeaders))
      if (name.toLowerCase() === 'origin') delete requestHeaders[name]
    done({ requestHeaders })
  })
}

export interface MeetingWindowOptions {
  origin: string
  /** 记录主进程的授权/选择器错误，切勿记录票据。 */
  onScreenError?(error: Error): void
}

/** 安装在专用会议窗口，须在 loadURL 前调用。旧版语音窗口继续使用 guardMicrophone。 */
export async function guardMeetingWindow(win: import('electron').BrowserWindow, options: MeetingWindowOptions): Promise<void> {
  const { desktopCapturer, Menu, session, systemPreferences, webContents } = await import('electron')
  const contents = win.webContents, partition = contents.session, origin = options.origin
  if (!same(origin, origin) || !['https:', 'app:'].includes(new URL(origin).protocol) || !new URL(origin).host) throw Error('需要明确的 HTTPS 或 app 页面来源')
  if (partition === session.defaultSession || webContents.getAllWebContents().some(w => w !== contents && w.session === partition))
    throw Error('会议窗口需要独立的 Electron session')
  const trusted = () => !contents.isDestroyed() && same(contents.getURL(), origin)
  contents.setWindowOpenHandler(() => ({ action: 'deny' }))
  contents.on('will-attach-webview', e => e.preventDefault())
  contents.on('will-frame-navigate', e => { if (!e.isMainFrame || !same(e.url, origin)) e.preventDefault() })
  // 系统选择器可直接由 OS 展示。此 partition 只允许专用窗口加载受信页面。
  partition.webRequest.onBeforeRequest({ urls: ['<all_urls>'] }, (r, done) => {
    const frame = r.resourceType === 'mainFrame' || r.resourceType === 'subFrame'
    done({ cancel: frame && (r.resourceType !== 'mainFrame' || r.webContentsId !== contents.id || !same(r.url, origin)) })
  })
  partition.setPermissionCheckHandler((sender, permission, requesting, details) =>
    sender === contents && trusted() && details.isMainFrame && same(requesting, origin) &&
    ((permission === 'media' && (details.mediaType === 'audio' || details.mediaType === 'video')) || permission === 'display-capture'))
  partition.setPermissionRequestHandler((sender, permission, done, d) => {
    if (sender !== contents || !trusted() || !d.isMainFrame || !same(d.requestingUrl, origin)) return done(false)
    const kinds = 'mediaTypes' in d ? d.mediaTypes ?? [] : []
    if (permission === 'display-capture') return done(!kinds.includes('audio'))
    if (permission !== 'media' || !kinds.length || !kinds.every(k => k === 'audio' || k === 'video')) return done(false)
    if (process.platform !== 'darwin') return done(true)
    void (async () => {
      for (const kind of kinds) {
        if (!trusted() || !await systemPreferences.askForMediaAccess(kind === 'audio' ? 'microphone' : 'camera')) return false
      }
      return trusted()
    })().then(done, () => done(false))
  })
  partition.setDisplayMediaRequestHandler((request, done) => {
    const allowed = () => trusted() && !!request.frame && request.frame === contents.mainFrame &&
      same(request.securityOrigin, origin) && request.videoRequested && !request.audioRequested && request.userGesture
    if (!allowed()) return done({})
    void (async () => {
      const all = await desktopCapturer.getSources({ types: ['screen', 'window'], thumbnailSize: { width: 0, height: 0 } })
      if (!all.length) throw Error('没有可共享的屏幕或窗口，请检查系统录屏权限')
      if (!allowed()) return undefined
      // 缺少系统选择器时，主进程展示来源名称。来源列表不会交给渲染进程。
      return new Promise<(typeof all)[number] | undefined>(resolve => {
        const menu = Menu.buildFromTemplate([
          { label: '选择要共享的屏幕或窗口', enabled: false },
          ...all.map(source => ({ label: source.name.replace(/&/g, '&&'), click: () => resolve(source) })),
          { type: 'separator' }, { label: '取消', click: () => resolve(undefined) },
        ])
        menu.popup({ window: win, callback: () => { setTimeout(() => resolve(undefined), 0) } })
      })
    })().then(source => done(source && allowed() ? { video: source } : {}), e => {
      done({}); options.onScreenError?.(e instanceof Error ? e : Error(String(e)))
    })
  }, { useSystemPicker: true })
  contents.once('destroyed', () => {
    partition.setPermissionCheckHandler(() => false)
    partition.setPermissionRequestHandler((_w, _p, answer) => answer(false))
    partition.setDisplayMediaRequestHandler((_request, done) => done({}), { useSystemPicker: false })
    partition.webRequest.onBeforeRequest({ urls: ['<all_urls>'] }, (_r, done) => done({ cancel: true }))
  })
}
