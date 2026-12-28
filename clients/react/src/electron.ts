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
