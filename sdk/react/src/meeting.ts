// 浏览器 SDK 和节点演示共用协议实现，此处仅声明公共类型。
// @ts-expect-error 上游是没有类型声明的浏览器模块
import * as native from '../../../internal/rtc/meeting.js'
import type { TicketSource, VoiceSignal } from './voice.ts'

export type MeetingSource = 'microphone' | 'camera' | 'screen'
export type VideoLayer = 'low' | 'high'
export type VideoLayerPreference = VideoLayer | 'auto'
export type MeetingSignal = VoiceSignal | 'connecting'
export type MeetingDiagnostic =
  | { type: 'layer-switch'; trackId: string; identity: string; source: MeetingSource; from: VideoLayer; to: VideoLayer; reason?: 'loss-with-nacks' | 'impaired-windows' | 'healthy-windows' }
  /** resumed：信令短暂中断后在同一场连接上恢复，媒体连接没有重建。 */
  | { type: 'joined' | 'reconnected'; elapsedMs: number; resumed?: boolean }
  | { type: 'first-media'; identity: string; source: MeetingSource; elapsedMs: number; path: 'unknown' | 'direct' | 'relay' }
export interface MeetingTicket { protocol: string; url: string; token: string }
export interface MeetingTrack { id: string; source: MeetingSource; layers?: VideoLayer[] }
export interface MeetingParticipant { identity: string; name: string; sid: string; tracks: MeetingTrack[] }
export interface MeetingLocalTrack { source: MeetingSource; stream: MediaStream | null }
export interface MeetingRemoteTrack extends MeetingLocalTrack { id: string; identity: string }
export interface MeetingConnection {
  readonly identity: string | undefined
  close(): void
  setSource(source: MeetingSource, enabled: boolean): Promise<void>
  setSubscription(id: string, enabled: boolean): void
  getVideoLayer(id: string): VideoLayer
  getVideoLayerPreference(id: string): VideoLayerPreference
  setVideoLayer(id: string, layer: VideoLayerPreference): void
}
export interface MeetingOptions {
  ticket: MeetingTicket
  ice?: RTCConfiguration
  signal?: AbortSignal
  refreshTicket?: TicketSource
  autoSubscribe?: boolean
  onParticipants?(participants: MeetingParticipant[]): void
  onState?(state: MeetingSignal): void
  onDiagnostic?(event: MeetingDiagnostic): void
  onLocalTrack?(track: MeetingLocalTrack): void
  onTrack?(track: MeetingRemoteTrack): void
  onError?(error: Error & { trackId?: string }): void
  /** 正在说话的人的 sid，含自己，仅在变化时回调。停顿约 0.7 秒才算说完；关麦、断线和离会立即移除。不传则不测量音量。 */
  onSpeaking?(sids: string[]): void
}
export const meetingProtocol = native.meetingProtocol as 'parley-rtc.v2'
export const joinMeeting = native.joinMeeting as (options: MeetingOptions) => Promise<MeetingConnection>

/** 保留远端音频和共享屏幕，摄像头仅订阅可见成员。 */
export function planMeetingSubscriptions(
  participants: readonly MeetingParticipant[],
  localIdentity: string,
  visible: ReadonlySet<string>,
  current: ReadonlySet<string> = new Set(),
) {
  const desired = new Set<string>()
  for (const member of participants) {
    if (member.identity === localIdentity) continue
    for (const track of member.tracks) {
      if (track.source !== 'camera' || visible.has(member.identity)) desired.add(track.id)
    }
  }
  return {
    desired,
    subscribe: [...desired].filter(id => !current.has(id)),
    unsubscribe: [...current].filter(id => !desired.has(id)),
  }
}
