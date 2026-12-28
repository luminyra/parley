'use client'

import { memo, useEffect, useReducer, useRef, useState } from 'react'
import { joinMeeting, type MeetingConnection, type MeetingParticipant, type MeetingSignal, type MeetingSource, type VideoLayerPreference } from './meeting.ts'
import type { TicketSource } from './voice.ts'

export interface MeetingCallProps {
  getTicket: TicketSource
  title?: string
  mediaKind?: 'audio' | 'video'
  ice?: RTCConfiguration
  onLeave?(): void | Promise<void>
  onError?(error: Error): void
}

const labels = { microphone: '麦克风', camera: '摄像头', screen: '屏幕共享' }
const states: Record<MeetingSignal | 'idle' | 'syncing', string> = {
  idle: '尚未加入', syncing: '席位同步中', waiting: '等待放行', connecting: '正在加入',
  connected: '已连接', reconnecting: '正在重连', closed: '已离开', removed: '已被移出',
  ended: '会议已结束', replaced: '已在其他设备加入', unauthorized: '无权加入', disconnected: '已断开',
}
interface Tile { key: string; label: string; source: MeetingSource; stream: MediaStream }
const LayerSelect = memo(function LayerSelect({ id, label, connection }: { id: string; label: string; connection: MeetingConnection }) {
  const [, refresh] = useReducer(n => n + 1, 0)
  return <label>{label}画质 <select value={connection.getVideoLayerPreference(id)} onChange={e => {
    connection.setVideoLayer(id, e.currentTarget.value as VideoLayerPreference); refresh()
  }}><option value="auto">自动</option><option value="high">高清</option><option value="low">低清</option></select></label>
})
const ParticipantList = memo(function ParticipantList({ people, connection }: { people: MeetingParticipant[]; connection: MeetingConnection | null }) {
  return <ul aria-label="参会成员">{people.map(p => <li key={p.sid}>{p.name || p.identity}
    {connection && p.identity !== connection.identity && p.tracks.filter(t => t.source !== 'microphone' && t.layers?.includes('low') && t.layers.includes('high')).map(t =>
      <LayerSelect key={t.id} id={t.id} label={(p.name || p.identity) + '的' + labels[t.source]} connection={connection} />)}
  </li>)}</ul>
})
const Playback = memo(function Playback({ tile }: { tile: Tile }) {
  const element = useRef<HTMLMediaElement | null>(null)
  useEffect(() => {
    const el = element.current
    if (!el) return
    el.srcObject = tile.stream
    void el.play().catch(() => {}) // 浏览器要求手势时可使用原生播放控件。
    return () => { el.pause(); el.srcObject = null }
  }, [tile.stream])
  return <figure><figcaption>{tile.label} · {labels[tile.source]}</figcaption>
    {tile.source === 'microphone'
      ? <audio ref={el => { element.current = el }} controls autoPlay />
      : <video ref={el => { element.current = el }} controls autoPlay muted playsInline style={{ maxWidth: '100%' }} />}
  </figure>
})

/** 组件按会议 ID 设置 key，切换会议时会立即释放前一个会议的设备。 */
export function MeetingCall({ getTicket, title = '会议', mediaKind = 'video', ice, onLeave, onError }: MeetingCallProps) {
  const active = useRef<AbortController | null>(null), call = useRef<MeetingConnection | null>(null)
  const [state, setState] = useState<MeetingSignal | 'idle' | 'syncing'>('idle')
  const [people, setPeople] = useState<MeetingParticipant[]>([]), [tiles, setTiles] = useState<Tile[]>([])
  const [local, setLocal] = useState<MeetingSource[]>([]), [busy, setBusy] = useState<MeetingSource[]>([])
  const [error, setError] = useState('')
  const [connection, setConnection] = useState<MeetingConnection | null>(null)
  function release() {
    const previous = active.current
    active.current = null; previous?.abort(); call.current?.close(); call.current = null
  }
  function resetMedia() { setPeople([]); setTiles([]); setLocal([]); setBusy([]); setConnection(null) }
  useEffect(() => {
    const hide = () => { release(); resetMedia(); setState('closed') }
    window.addEventListener('pagehide', hide)
    return () => { window.removeEventListener('pagehide', hide); release() }
  }, [])
  function report(cause: unknown) {
    const e = cause instanceof Error ? cause : Error(String(cause))
    setError(e.message); onError?.(e)
  }
  async function enter() {
    if (active.current) return
    const controller = new AbortController(); active.current = controller
    const current = () => active.current === controller
    const tile = (key: string, label: string, source: MeetingSource, stream: MediaStream | null, mine: boolean) => {
      if (!current() || (mine && source === 'microphone')) return
      setTiles(old => [...old.filter(t => t.key !== key), ...(stream ? [{ key, label, source, stream }] : [])])
    }
    resetMedia(); setState('connecting'); setError('')
    try {
      const ticket = await getTicket({ signal: controller.signal })
      if (!current()) return
      if ('state' in ticket) { active.current = null; setState(ticket.state); return }
      const conn = await joinMeeting({ ticket, ice, signal: controller.signal, refreshTicket: getTicket,
        onState(s) {
          if (!current()) return
          setState(s)
          if (!['connecting', 'connected', 'reconnecting'].includes(s)) { active.current = null; call.current = null; resetMedia() }
        },
        onParticipants(p) { if (current()) setPeople(p) },
        onLocalTrack({ source, stream }) {
          if (!current()) return
          setLocal(old => [...old.filter(s => s !== source), ...(stream ? [source] : [])])
          tile('local-' + source, '我', source, stream, true)
        },
        onTrack({ identity, id, source, stream }) { tile('remote-' + id, identity, source, stream, false) },
        onError(e) { if (current()) report(e) },
      })
      if (current()) { call.current = conn; setConnection(conn) } else conn.close()
    } catch (e) {
      if (!current()) return
      active.current = null
      const reason = e instanceof Error && 'reason' in e ? e.reason : undefined
      setState(reason === 'unauthorized' || reason === 'removed' || reason === 'ended' ? reason : 'disconnected')
      report(e)
    }
  }
  async function toggle(source: MeetingSource) {
    const connection = call.current, controller = active.current
    if (!connection || !controller || busy.includes(source)) return
    setError(''); setBusy(old => [...old, source])
    try { await connection.setSource(source, !local.includes(source)) }
    catch (e) { if (controller === active.current && !(e instanceof Error && e.name === 'AbortError')) report(e) }
    finally { if (controller === active.current) setBusy(old => old.filter(s => s !== source)) }
  }
  async function leave() {
    release(); resetMedia(); setState('closed')
    try { await onLeave?.() } catch (e) { report(e) }
  }
  const connected = state === 'connected', joined = connected || state === 'reconnecting' || state === 'connecting'
  const sources: MeetingSource[] = mediaKind === 'video' ? ['microphone', 'camera', 'screen'] : ['microphone']
  return <section aria-label={title}><h2>{title}</h2><p role="status">{states[state]}</p>
    {error && <p role="alert">{error}</p>}
    {joined ? <button type="button" onClick={() => void leave()}>离开会议</button>
      : !['ended', 'removed', 'unauthorized'].includes(state) && <button type="button" onClick={() => void enter()}>加入会议</button>}
    {connected && sources.map(s => <button type="button" key={s} disabled={busy.includes(s)} aria-pressed={local.includes(s)}
      onClick={() => void toggle(s)}>{local.includes(s) ? '关闭' : '开启'}{labels[s]}</button>)}
    {!!people.length && <ParticipantList people={people} connection={connection} />}
    {tiles.map(t => <Playback key={t.key} tile={t} />)}
  </section>
}
