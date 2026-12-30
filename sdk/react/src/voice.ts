// 协议只有一份实现：internal/rtc/voice.js。这里只补类型，不改行为。
// @ts-expect-error 上游是没有类型声明的浏览器模块
import * as voice from '../../../internal/rtc/voice.js'

export const PROTOCOL = 'parley-rtc.v1'

/** 业务后端转发的 Parley 领票响应，原样交给组件。 */
export type TicketResponse =
  | { protocol: string; url: string; token: string; role?: string }
  | { state: 'waiting' | 'syncing' }

export type TicketSource = (request: { signal: AbortSignal }) => Promise<TicketResponse>

/** voice.js 的终态，加上它自己的重连状态。 */
export type VoiceSignal =
  | 'connected'
  | 'reconnecting'
  | 'closed'
  | 'removed'
  | 'ended'
  | 'replaced'
  | 'waiting'
  | 'unauthorized'
  | 'disconnected'

export interface VoiceConnection {
  readonly pc: RTCPeerConnection | undefined
  close(): void
  /** 返回实际状态：服务器禁麦时传 true 也得到 false。 */
  setMicrophone(enabled: boolean): boolean
}

export interface JoinOptions {
  url: string
  token: string
  stream: MediaStream
  ice?: RTCConfiguration
  refreshTicket?: TicketSource
  onTrack(stream: MediaStream): void
  onState?(state: VoiceSignal): void
  onPermission?(microphone: boolean): void
  signal?: AbortSignal
}

export const joinVoice = voice.joinVoice as (options: JoinOptions) => Promise<VoiceConnection>

/** 向同源的业务接口 POST 领票，401/403/404/410 会变成对应的终态。 */
export function ticketRefresher(path: string, credential?: string): TicketSource {
  // 服务端渲染时没有 location，也不会领票。
  if (typeof location === 'undefined') return () => Promise.reject(Error('Browser only'))
  return voice.ticketRefresher(path, credential)
}
