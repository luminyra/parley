import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { joinMeeting, type MeetingConnection, type MeetingOptions, type MeetingParticipant } from '../src/meeting.ts'

const ticket = { protocol: 'parley-rtc.v2', url: 'wss://rtc.test/rtc/v2', token: 'test' }
const sockets: Socket[] = []
const peers: Peer[] = []
let call: MeetingConnection | undefined
class Socket {
  static OPEN = 1
  readyState = Socket.OPEN
  onopen?: () => void
  onclose?: (event?: { code: number }) => void
  onmessage?: (m: { data: string }) => void
  offers: string[] = []
  messages: { type: string; id?: string; track?: string; layer?: string; sdp?: string; layerSwitch?: boolean; request?: number; token?: string; resumable?: boolean; pipes?: string[] }[] = []
  lastOfferID = ''
  answer = true
  answerSwitch = false
  constructor() { sockets.push(this); queueMicrotask(() => this.onopen?.()) }
  send(data: string) {
    const m = JSON.parse(data)
    this.messages.push(m)
    if (m.type === 'subscribe' || m.type === 'publish') {
      if (m.type === 'subscribe') this.offers.push(m.track)
      this.lastOfferID = m.id
      if (this.answer) queueMicrotask(() => this.receive({ type: 'answer', id: m.id, sdp: 'answer', layerSwitch: this.answerSwitch }))
    }
  }
  closed?: number
  close(code?: number) { this.readyState = 3; this.closed = code }
  receive(m: object) { this.onmessage?.({ data: JSON.stringify(m) }) }
  joined(identity = 'self', videoLayers = false, layerSwitch = false) { this.receive({ type: 'joined', identity, videoLayers, layerSwitch, sid: identity + '-session' }) }
}
class Peer extends EventTarget {
  connectionState = 'new'
  onconnectionstatechange?: () => void
  ontrack?: (event: { track: { kind: string, onended?: () => void, stop(): void } }) => void
  constructor() { super(); peers.push(this) }
  change(state: string) { this.connectionState = state; this.onconnectionstatechange?.() }
  iceGatheringState = 'complete'
  localDescription = { sdp: 'offer' }
  addTransceiver() {}
  async createOffer() {}
  async setLocalDescription() {}
  async setRemoteDescription() {}
  async getStats() { return new Map() }
  close() {}
}
function deliverVideoTrack(peer: Peer) {
  vi.stubGlobal('MediaStream', class { constructor(private tracks: object[]) {} getTracks() { return this.tracks } })
  const track = { kind: 'video', stop: vi.fn(), onended: undefined as (() => void) | undefined }
  peer.ontrack?.({ track }); return track
}
const people = (n: number): MeetingParticipant[] => Array.from({ length: n }, (_, i) => ({
  identity: 'p' + i, sid: 's' + i, name: '', tracks: [{ id: 't' + i, source: 'camera' }],
}))
async function join(options: Partial<MeetingOptions>, videoLayers = false, layerSwitch = false) {
  const promise = joinMeeting({ ticket, ...options })
  const ws = sockets[0]!
  ws.joined('self', videoLayers, layerSwitch); call = await promise
  return ws
}
beforeEach(() => { vi.useFakeTimers(); vi.stubGlobal('WebSocket', Socket); vi.stubGlobal('RTCPeerConnection', Peer) })
afterEach(() => { call?.close(); call = undefined; sockets.length = peers.length = 0; vi.unstubAllGlobals(); vi.useRealTimers() })

test.each(['camera', 'microphone'] as const)('starts both media types in the first wave of a %s-heavy roster', async dominant => {
  const ws = await join({}), roster = people(21)
  for (const p of roster) p.tracks[0]!.source = dominant
  roster[20]!.tracks[0]!.source = dominant === 'camera' ? 'microphone' : 'camera'
  ws.answer = false
  ws.receive({ type: 'state', participants: roster })
  const batches: string[][] = []
  let answered = 0
  while (answered < roster.length) {
    await vi.advanceTimersByTimeAsync(0)
    const batch = ws.messages.filter(m => m.type === 'subscribe').slice(answered)
    expect(batch.length).toBeGreaterThan(0); expect(batch.length).toBeLessThanOrEqual(4)
    batches.push(batch.map(m => m.track!)); answered += batch.length
    for (const m of batch) ws.receive({ type: 'answer', id: m.id, sdp: 'answer' })
  }
  expect(batches.findIndex(batch => batch.includes('t20')) + 1).toBe(1)
  expect(batches[0]).toContain('t0')
  expect(batches.flat().filter(id => id !== 't20')).toEqual(people(20).map(p => p.tracks[0]!.id))
})

test('selecting tracks in bulk uses the validated roster index', async () => {
  let reads = 0
  const roster = people(128)
  const ws = await join({ autoSubscribe: false, onParticipants(participants) {
    for (const p of participants) {
      const tracks = p.tracks
      Object.defineProperty(p, 'tracks', { get() { reads++; return tracks } })
    }
  } })
  ws.receive({ type: 'state', participants: roster })
  for (const p of roster) call!.setSubscription(p.tracks[0]!.id, true)
  await vi.advanceTimersByTimeAsync(0)
  expect(ws.offers).toEqual(roster.map(p => p.tracks[0]!.id))
  expect(reads).toBe(0)
})

test.each([true, false])('preserves explicit subscriptions across reconnect with autoSubscribe=%s', async autoSubscribe => {
  const roster = people(3)
  const ws = await join({ autoSubscribe, refreshTicket: async () => ticket })
  ws.receive({ type: 'state', participants: roster })
  call!.setSubscription('t0', true); call!.setSubscription('t1', false)
  await vi.advanceTimersByTimeAsync(0)
  ws.close(); ws.onclose?.()
  await vi.advanceTimersByTimeAsync(400)
  const next = sockets[1]!
  next.joined(); next.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(0)
  expect(next.offers).toEqual(autoSubscribe ? ['t0', 't2'] : ['t0'])
  call!.setSubscription('t1', true)
  await vi.advanceTimersByTimeAsync(0)
  expect(next.offers.at(-1)).toBe('t1')
})

test.each([true, false])('can revoke a known track during disconnection or handshake with autoSubscribe=%s', async autoSubscribe => {
  const roster = people(3)
  const ws = await join({ autoSubscribe, refreshTicket: async () => ticket })
  ws.receive({ type: 'state', participants: roster })
  for (const p of roster) call!.setSubscription(p.tracks[0]!.id, true)
  await vi.advanceTimersByTimeAsync(0)
  ws.close(); ws.onclose?.()
  await vi.advanceTimersByTimeAsync(0)
  call!.setSubscription('t0', false)
  call!.setSubscription('unknown', !autoSubscribe)
  await vi.advanceTimersByTimeAsync(400)
  const next = sockets[1]!
  call!.setSubscription('t1', false)
  next.joined(); next.receive({ type: 'state', participants: [...roster, { identity: 'new', sid: 'new', tracks: [{ id: 'unknown', source: 'screen' }] }] })
  await vi.advanceTimersByTimeAsync(0)
  expect(next.offers).toEqual(autoSubscribe ? ['t2', 'unknown'] : ['t2'])
})

test.each([true, false])('resets choices for a different joined identity with autoSubscribe=%s', async autoSubscribe => {
  const roster = people(2)
  const ws = await join({ autoSubscribe, refreshTicket: async () => ticket })
  ws.receive({ type: 'state', participants: roster })
  call!.setSubscription('t0', !autoSubscribe)
  ws.close(); ws.onclose?.()
  await vi.advanceTimersByTimeAsync(400)
  const next = sockets[1]!
  next.joined('other-account')
  call!.setSubscription('t1', !autoSubscribe) // 新身份尚未收到目录，旧目录不能用于选轨。
  next.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(0)
  expect(next.offers).toEqual(autoSubscribe ? ['t0', 't1'] : [])
})

test('removed tracks stop polling stats and new publications require a fresh manual selection', async () => {
  const stats = vi.spyOn(Peer.prototype, 'getStats')
  const ws = await join({ autoSubscribe: false, onDiagnostic() {} })
  const roster = people(1)
  ws.receive({ type: 'state', participants: roster }); call!.setSubscription('t0', true)
  await vi.advanceTimersByTimeAsync(0)
  ws.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(210)
  expect(stats).toHaveBeenCalledTimes(2)
  ws.receive({ type: 'state', participants: [] })
  roster[0]!.tracks[0]!.id = 'republished'
  ws.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(1000)
  expect(stats).toHaveBeenCalledTimes(2)
  expect(ws.offers).toEqual(['t0'])
  call!.setSubscription('republished', true)
  await vi.advanceTimersByTimeAsync(0)
  expect(ws.offers).toEqual(['t0', 'republished'])
  expect(stats).toHaveBeenCalledTimes(3)
})

test.each([true, false])('recovers only the failed media transport on the live socket with autoSubscribe=%s', async autoSubscribe => {
  const onError = vi.fn()
  const ws = await join({ autoSubscribe, onError })
  ws.receive({ type: 'state', participants: people(2) })
  if (!autoSubscribe) { call!.setSubscription('t0', true); call!.setSubscription('t1', true) }
  await vi.advanceTimersByTimeAsync(0)
  peers[1]!.change('disconnected')
  await vi.advanceTimersByTimeAsync(5900)
  peers[1]!.change('connected'); peers[0]!.change('failed')
  await vi.advanceTimersByTimeAsync(500)
  expect(ws.offers).toEqual(['t0', 't1', 't0'])
  expect(sockets).toHaveLength(1); expect(onError).not.toHaveBeenCalled()
})

test('retries a prolonged media disconnect after the grace period', async () => {
  const ws = await join({})
  ws.receive({ type: 'state', participants: people(1) }); await vi.advanceTimersByTimeAsync(0)
  peers[0]!.change('disconnected'); await vi.advanceTimersByTimeAsync(5999)
  expect(ws.offers).toEqual(['t0'])
  await vi.advanceTimersByTimeAsync(501)
  expect(ws.offers).toEqual(['t0', 't0'])
})

test('recovers an ended receiver track when it is still published', async () => {
  const onTrack = vi.fn(), ws = await join({ onTrack })
  ws.receive({ type: 'state', participants: people(1) }); await vi.advanceTimersByTimeAsync(0)
  const track = deliverVideoTrack(peers[0]!); track.onended?.(); peers[0]!.change('failed')
  await vi.advanceTimersByTimeAsync(500)
  expect(ws.offers).toEqual(['t0', 't0']); expect(track.stop).toHaveBeenCalledTimes(1)
  expect(onTrack.mock.calls.at(-1)?.[0]).toMatchObject({ id: 't0', stream: null })
})

test('bounds retries after node transport failures and allows explicit recovery', async () => {
  const onError = vi.fn()
  const ws = await join({ onError }), roster = { type: 'state', participants: people(1) }
  ws.receive(roster); await vi.advanceTimersByTimeAsync(0)
  for (let i = 0; i < 5; i++) {
    const id = ws.lastOfferID
    ws.receive({ type: 'error', id, reason: 'transport_failed' }); ws.receive({ type: 'drop', id }); ws.receive(roster)
    await vi.advanceTimersByTimeAsync(4000)
  }
  expect(ws.offers).toHaveLength(5); expect(onError).toHaveBeenCalledTimes(1)
  expect(onError.mock.calls[0]![0].message).toContain('transport_failed')
  expect(onError.mock.calls[0]![0].trackId).toBe('t0')
  call!.setSubscription('t0', true); await vi.advanceTimersByTimeAsync(0)
  expect(ws.offers).toHaveLength(6)
})

test.each(['peer failure', 'signaling error', 'track ended', 'short connection'])('counts only stable connected time when recovery starts via %s', async trigger => {
  const onError = vi.fn(), ws = await join({ onError })
  ws.receive({ type: 'state', participants: people(1) }); await vi.advanceTimersByTimeAsync(0)
  for (let i = 0; i < 4; i++) {
    peers.at(-1)!.change('failed'); await vi.advanceTimersByTimeAsync(4000)
  }
  const peer = peers.at(-1)!
  peer.change('connected'); await vi.advanceTimersByTimeAsync(trigger === 'short connection' ? 9000 : 10000)
  if (trigger === 'short connection') { peer.change('disconnected'); await vi.advanceTimersByTimeAsync(6000) }
  else if (trigger === 'signaling error') ws.receive({ type: 'error', id: ws.lastOfferID, reason: 'transport_failed' })
  else if (trigger === 'track ended') deliverVideoTrack(peer).onended?.()
  else peer.change('failed')
  await vi.advanceTimersByTimeAsync(500)
  expect(ws.offers).toHaveLength(trigger === 'short connection' ? 5 : 6)
  expect(onError).toHaveBeenCalledTimes(trigger === 'short connection' ? 1 : 0)
})

test('reports a permanent rejection once without retrying on later rosters', async () => {
  const onError = vi.fn(), ws = await join({ onError }), roster = { type: 'state', participants: people(1) }
  ws.receive(roster); await vi.advanceTimersByTimeAsync(0)
  ws.receive({ type: 'error', id: ws.lastOfferID, reason: 'unsupported_codec' }); ws.receive(roster)
  await vi.advanceTimersByTimeAsync(5000)
  expect(ws.offers).toEqual(['t0']); expect(onError).toHaveBeenCalledTimes(1)
  expect(onError.mock.calls[0]![0]).toMatchObject({ message: 'unsupported_codec', trackId: 't0' })
})

test('queues one retry after a busy reply during negotiation', async () => {
  const onError = vi.fn(), ws = await join({ onError }); ws.answer = false
  ws.receive({ type: 'state', participants: people(1) }); await vi.advanceTimersByTimeAsync(0)
  ws.receive({ type: 'error', id: ws.lastOfferID, reason: 'busy' }); ws.answer = true
  await vi.advanceTimersByTimeAsync(500)
  expect(ws.offers).toEqual(['t0', 't0']); expect(onError).not.toHaveBeenCalled()
})

test.each(['unselect', 'unpublish', 'leave'])('cancels a pending single-track retry on %s', async action => {
  const ws = await join({})
  ws.receive({ type: 'state', participants: people(1) }); await vi.advanceTimersByTimeAsync(0)
  peers[0]!.change('failed')
  if (action === 'leave') call!.close()
  else if (action === 'unselect') call!.setSubscription('t0', false)
  else ws.receive({ type: 'state', participants: [] })
  await vi.advanceTimersByTimeAsync(5000)
  expect(ws.offers).toEqual(['t0'])
})

function layeredRoster() {
  const roster = people(4)
  for (const p of roster) p.tracks[0]!.layers = ['low', 'high']
  roster[1]!.tracks[0]!.source = 'screen'; roster[2]!.tracks[0]!.source = 'microphone'; roster[3]!.identity = 'self'
  return roster
}
const subscriptionLayers = (ws: Socket) => ws.messages.filter(m => m.type === 'subscribe').map(m => [m.track, m.layer ?? 'default'])
const layerCommands = (ws: Socket) => ws.messages.filter(m => m.type === 'set-layer')

async function negotiatedSwitch(joined = true, answered = true) {
  const onTrack = vi.fn(), ws = await join({ onTrack }, true, joined)
  ws.answerSwitch = answered
  const roster = layeredRoster().slice(0, 3)
  ws.receive({ type: 'state', participants: roster }); await vi.advanceTimersByTimeAsync(0)
  const offers = ws.messages.filter(m => m.type === 'subscribe'), index = offers.findIndex(m => m.track === 't0')
  const op = offers[index]!, peer = peers[index]!, track = deliverVideoTrack(peer)
  return { ws, op, peer, track, onTrack, roster }
}

test('matches only the latest switch acknowledgment and keeps the remote track and connection', async () => {
  const { ws, op, peer, track, onTrack, roster } = await negotiatedSwitch()
  const close = vi.spyOn(peer, 'close')
  expect(Object.fromEntries(ws.messages.filter(m => m.type === 'subscribe').map(m => [m.track, m.layerSwitch]))).toEqual({ t0: true, t1: true, t2: undefined })
  call!.setVideoLayer('t0', 'low'); ws.receive({ type: 'state', participants: roster })
  call!.setVideoLayer('t0', 'high'); call!.setVideoLayer('t0', 'low')
  const commands = layerCommands(ws)
  expect(commands.map(m => [m.id, m.request, m.layer])).toEqual([[op.id, 1, 'low'], [op.id, 2, 'high'], [op.id, 3, 'low']])
  ws.receive({ ...commands[0], type: 'layer-changed' }); ws.receive({ ...commands[1], type: 'layer-rejected' })
  ws.receive({ ...commands[2], type: 'layer-changed', layer: 'high' })
  expect(call!.getVideoLayer('t0')).toBe('high')
  ws.receive({ ...commands[2], type: 'layer-changed' }); await vi.advanceTimersByTimeAsync(5500)
  expect(call!.getVideoLayer('t0')).toBe('low'); expect(call!.getVideoLayerPreference('t0')).toBe('low')
  expect(peers).toHaveLength(3); expect(close).not.toHaveBeenCalled(); expect(track.stop).not.toHaveBeenCalled(); expect(onTrack).toHaveBeenCalledOnce()
})

test.each(['rejected', 'timeout'] as const)('rebuilds only the selected subscription after an in-place switch is %s', async reason => {
  const { ws, op, track } = await negotiatedSwitch()
  call!.setVideoLayer('t0', 'low'); const cmd = layerCommands(ws)[0]!
  if (reason === 'rejected') ws.receive({ ...cmd, type: 'layer-rejected' })
  else { await vi.advanceTimersByTimeAsync(4999); expect(track.stop).not.toHaveBeenCalled(); await vi.advanceTimersByTimeAsync(1) }
  await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws).slice(3)).toEqual([['t0', 'low']]); expect(track.stop).toHaveBeenCalledOnce()
  expect(ws.messages.filter(m => m.type === 'drop').map(m => m.id)).toEqual([op.id]); expect(peers).toHaveLength(4)
  call!.setVideoLayer('t0', 'high'); ws.receive({ ...cmd, type: 'layer-changed' }); expect(call!.getVideoLayer('t0')).toBe('low')
  const next = layerCommands(ws).at(-1)!; expect(next.id).not.toBe(cmd.id); expect(next.request).toBe(1)
  ws.receive({ ...next, type: 'layer-changed' }); await vi.advanceTimersByTimeAsync(5100)
  expect(call!.getVideoLayer('t0')).toBe('high'); expect(peers).toHaveLength(4)
})

test.each(['no joined capability', 'no answer capability'])('uses a fresh connection with %s', async missing => {
  const { ws, op } = await negotiatedSwitch(missing !== 'no joined capability', missing !== 'no answer capability')
  expect(op.layerSwitch).toBe(missing === 'no joined capability' ? undefined : true)
  call!.setVideoLayer('t0', 'low'); await vi.advanceTimersByTimeAsync(0)
  expect(layerCommands(ws)).toHaveLength(0); expect(subscriptionLayers(ws).slice(3)).toEqual([['t0', 'low']])
})

test.each(['unsubscribe', 'remove', 'leave', 'disconnect'])('discards an outstanding switch on %s', async action => {
  const { ws } = await negotiatedSwitch()
  call!.setVideoLayer('t0', 'low'); const cmd = layerCommands(ws)[0]!
  if (action === 'unsubscribe') call!.setSubscription('t0', false)
  if (action === 'remove') ws.receive({ type: 'state', participants: [] })
  if (action === 'leave') call!.close()
  if (action === 'disconnect') { ws.close(); ws.onclose?.() }
  ws.receive({ ...cmd, type: 'layer-changed' }); await vi.advanceTimersByTimeAsync(6000)
  expect(ws.offers).toHaveLength(3); expect(peers).toHaveLength(3)
})

test.each(['answer-first', 'roster-first'])('restores the default high layer in place after starting on low (%s)', async order => {
  const ws = await join({}, true, true), roster = layeredRoster().slice(0, 1), track = roster[0]!.tracks[0]!
  ws.answer = false; track.layers = ['low']; ws.receive({ type: 'state', participants: roster }); await vi.advanceTimersByTimeAsync(0)
  const answer = () => ws.receive({ type: 'answer', id: ws.lastOfferID, sdp: 'answer', layer: 'low', layerSwitch: true })
  const both = () => { track.layers = ['low', 'high']; ws.receive({ type: 'state', participants: roster }) }
  if (order === 'answer-first') answer(); else both()
  await vi.advanceTimersByTimeAsync(0)
  if (order === 'answer-first') both(); else answer()
  await vi.advanceTimersByTimeAsync(0); both()
  expect(layerCommands(ws)).toEqual([{ type: 'set-layer', layer: 'high', id: ws.lastOfferID, request: 1 }]); expect(peers).toHaveLength(1)
  ws.receive({ ...layerCommands(ws)[0], type: 'layer-changed' }); expect(call!.getVideoLayer('t0')).toBe('high')
})

test.each(['answer-first', 'roster-first'])('restores the default high layer when only low was initially available (%s)', async order => {
  const ws = await join({}, true), roster = layeredRoster().slice(0, 2), track = roster[0]!.tracks[0]!
  ws.answer = false; track.layers = ['low']; ws.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(0)
  const [video, other] = ws.messages.filter(m => m.type === 'subscribe')
  const first = vi.spyOn(peers[0]!, 'close'), untouched = vi.spyOn(peers[1]!, 'close')
  ws.receive({ type: 'answer', id: other!.id, sdp: 'answer', layer: 'high' })
  const answer = () => ws.receive({ type: 'answer', id: video!.id, sdp: 'answer', layer: 'low' })
  const both = () => { track.layers = ['low', 'high']; ws.receive({ type: 'state', participants: roster }) }
  if (order === 'answer-first') answer(); else both()
  await vi.advanceTimersByTimeAsync(0); expect(first).not.toHaveBeenCalled()
  if (order === 'answer-first') both(); else answer()
  await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws)).toEqual([['t0', 'default'], ['t1', 'default'], ['t0', 'high']])
  // A duplicate old answer or unchanged roster must not rebuild either transport again.
  ws.receive({ type: 'answer', id: ws.lastOfferID, sdp: 'answer', layer: 'high' }); answer(); both()
  await vi.advanceTimersByTimeAsync(0)
  expect(first).toHaveBeenCalledOnce(); expect(untouched).not.toHaveBeenCalled(); expect(ws.offers).toHaveLength(3)
})

test.each(['low', 'unsubscribe'])('keeps a user action during a low-first roster update (%s)', async action => {
  const roster = layeredRoster().slice(0, 1), track = roster[0]!.tracks[0]!
  const ws = await join({ onParticipants(participants) {
    if (!participants[0]?.tracks[0]?.layers?.includes('high')) return
    if (action === 'low') call!.setVideoLayer('t0', 'low'); else call!.setSubscription('t0', false)
  } }, true)
  ws.answer = false; track.layers = ['low']; ws.receive({ type: 'state', participants: roster }); await vi.advanceTimersByTimeAsync(0)
  const old = ws.lastOfferID
  track.layers = ['low', 'high']; ws.receive({ type: 'state', participants: roster })
  ws.receive({ type: 'answer', id: old, sdp: 'answer', layer: 'low' }); await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws)).toEqual(action === 'low' ? [['t0', 'default'], ['t0', 'low']] : [['t0', 'default']])
})

test('a node without layer negotiation never exposes unsupported selections to the UI', async () => {
  const onParticipants = vi.fn(), ws = await join({ onParticipants }), roster = layeredRoster()
  ws.receive({ type: 'state', participants: roster }); call!.setVideoLayer('t0', 'low'); await vi.advanceTimersByTimeAsync(0)
  expect(onParticipants.mock.calls[0]![0][0].tracks[0]).not.toHaveProperty('layers')
  expect(call!.getVideoLayer('t0')).toBe('high'); expect(ws.messages.some(m => m.layer)).toBe(false)
})

test('preselects a remote video layer without subscribing and rebuilds only the changed track', async () => {
  const ws = await join({ autoSubscribe: false }, true), roster = layeredRoster()
  ws.receive({ type: 'state', participants: roster })
  call!.setVideoLayer('t0', 'low'); call!.setVideoLayer('t2', 'low'); call!.setVideoLayer('t3', 'low')
  expect(peers).toHaveLength(0)
  expect(call!.getVideoLayer('t0')).toBe('low'); expect(call!.getVideoLayer('t2')).toBe('high'); expect(call!.getVideoLayer('t3')).toBe('high')
  call!.setSubscription('t0', true); call!.setSubscription('t1', true); await vi.advanceTimersByTimeAsync(0)
  const first = vi.spyOn(peers[0]!, 'close'), other = vi.spyOn(peers[1]!, 'close')
  call!.setVideoLayer('t0', 'low'); call!.setVideoLayer('t0', 'high'); call!.setVideoLayer('t0', 'high')
  await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws)).toEqual([['t0', 'low'], ['t1', 'default'], ['t0', 'default']])
  expect(first).toHaveBeenCalledOnce(); expect(other).not.toHaveBeenCalled()
})

test.each(['self', 'another'])('retains an offline layer change only for the same joined identity (%s)', async identity => {
  const ws = await join({ refreshTicket: async () => ticket }, true), roster = layeredRoster().slice(0, 2)
  ws.receive({ type: 'state', participants: roster }); call!.setVideoLayer('t1', 'low'); await vi.advanceTimersByTimeAsync(0)
  ws.close(); ws.onclose?.(); await vi.advanceTimersByTimeAsync(0)
  call!.setVideoLayer('t0', 'low'); await vi.advanceTimersByTimeAsync(400)
  const next = sockets[1]!; next.joined(identity, true); next.receive({ type: 'state', participants: roster }); await vi.advanceTimersByTimeAsync(0)
  const expected = identity === 'self' ? 'low' : 'default'
  expect(subscriptionLayers(next)).toEqual([['t0', expected], ['t1', expected]])
})

test('honors advertised layers, removes stale selections and waits for low to be announced', async () => {
  const ws = await join({}, true), roster = layeredRoster().slice(0, 1), track = roster[0]!.tracks[0]!
  track.layers = ['high']; ws.receive({ type: 'state', participants: roster }); call!.setVideoLayer('t0', 'low')
  expect(call!.getVideoLayer('t0')).toBe('high'); await vi.advanceTimersByTimeAsync(0)
  track.layers = ['low', 'high']; ws.receive({ type: 'state', participants: roster }); call!.setVideoLayer('t0', 'low'); await vi.advanceTimersByTimeAsync(0)
  ws.receive({ type: 'state', participants: [] }); ws.receive({ type: 'state', participants: roster }); await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws)).toEqual([['t0', 'default'], ['t0', 'low'], ['t0', 'default']])
  expect(call!.getVideoLayer('t0')).toBe('high')
})

async function adaptiveVideo(source: 'camera' | 'screen' = 'camera', diagnostic = false, layerSwitch = false) {
  const inbound = { type: 'inbound-rtp', kind: 'video', ssrc: 123, framesDecoded: 1, packetsLost: 0, packetsReceived: 1, freezeCount: 0, nackCount: 0 as number | undefined }
  const stats = vi.spyOn(Peer.prototype, 'getStats').mockImplementation(async () => new Map([['v', { ...inbound }]]))
  const onDiagnostic = diagnostic ? vi.fn() : undefined
  const ws = await join({ onDiagnostic, refreshTicket: async () => ticket }, true, layerSwitch)
  ws.answerSwitch = layerSwitch
  const participants = layeredRoster().slice(0, 1); participants[0]!.tracks[0]!.source = source
  ws.receive({ type: 'state', participants }); await vi.advanceTimersByTimeAsync(0)
  const tick = async (frames: number, received = 92, lost = 0, freezes = 0, nacks = 0) => {
    if (inbound.nackCount !== undefined) inbound.nackCount += nacks
    inbound.framesDecoded += frames; inbound.packetsReceived += received; inbound.packetsLost += lost; inbound.freezeCount += freezes
    ws.receive({ type: 'pong' }); await vi.advanceTimersByTimeAsync(1000)
  }
  const healthy = async (windows: number) => { for (let i = 0; i < windows; i++) await tick(10) }
  const loss = () => tick(3, 92, 8)
  return { ws, tick, healthy, loss, stats, inbound, participants, onDiagnostic }
}

test('a healthy camera with repeated NACKs and multiple new losses can step down in one stats window', async () => {
  const { ws, healthy, tick, stats, onDiagnostic } = await adaptiveVideo('camera', true, true)
  await healthy(1); await tick(3, 92, 8, 0, 2)
  expect(stats).toHaveBeenCalledTimes(3)
  expect(layerCommands(ws).map(m => m.layer)).toEqual(['low'])
  expect(onDiagnostic).toHaveBeenCalledWith(expect.objectContaining({ type: 'layer-switch', reason: 'loss-with-nacks' }))
})

test.each(['startup', 'below-loss-threshold', 'one-lost-packet', 'one-nack', 'freeze-only', 'old-nacks', 'nacks-unavailable', 'nacks-reset', 'new-ssrc', 'screen', 'manual'] as const)(
  'keeps the normal policy when early camera congestion evidence is incomplete (%s)', async scenario => {
    const { ws, tick, inbound } = await adaptiveVideo(scenario === 'screen' ? 'screen' : 'camera', false, true)
    if (scenario !== 'startup') await tick(10, 92, 0, 0, 10)
    if (scenario === 'manual') call!.setVideoLayer('t0', 'high')
    if (scenario === 'nacks-unavailable') inbound.nackCount = undefined
    if (scenario === 'nacks-reset') inbound.nackCount = 0
    if (scenario === 'new-ssrc') inbound.ssrc++
    const packets = scenario === 'one-lost-packet' ? 2 : 93
    const lost = scenario === 'one-lost-packet' ? 1 : scenario === 'below-loss-threshold' ? 7 : scenario === 'freeze-only' ? 0 : 9
    const nacks = scenario === 'one-nack' ? 1 : scenario === 'old-nacks' ? 0 : 2
    await tick(scenario === 'freeze-only' ? 0 : 3, packets, lost, 0, nacks)
    expect(layerCommands(ws)).toHaveLength(0)
  })

test('automatic decisions reuse one subscription, waiting for its acknowledged layer before resampling', async () => {
  const { ws, loss, healthy } = await adaptiveVideo('camera', false, true)
  await loss(); await loss(); await loss()
  expect(call!.getVideoLayer('t0')).toBe('high'); expect(layerCommands(ws)).toHaveLength(1)
  const low = layerCommands(ws)[0]!; ws.receive({ ...low, type: 'layer-changed' })
  await healthy(8); expect(layerCommands(ws)).toHaveLength(1)
  await healthy(1); const high = layerCommands(ws)[1]!
  expect([high.id, high.layer, high.request]).toEqual([low.id, 'high', 2]); expect(call!.getVideoLayer('t0')).toBe('low')
  ws.receive({ ...high, type: 'layer-changed' }); expect(call!.getVideoLayer('t0')).toBe('high'); expect(peers).toHaveLength(1)
})

test('auto uses receiver deltas and shares stats polling with first-media reporting', async () => {
  const { ws, tick, healthy, loss, stats, onDiagnostic } = await adaptiveVideo('camera', true)
  expect(call!.getVideoLayerPreference('t0')).toBe('auto'); expect(call!.getVideoLayer('t0')).toBe('high')
  expect(stats).toHaveBeenCalledTimes(1); expect(onDiagnostic!.mock.calls.filter(([e]) => e.type === 'first-media')).toHaveLength(1)
  await loss(); await tick(3, 93, 7); await loss()
  expect(ws.offers).toHaveLength(1); expect(stats).toHaveBeenCalledTimes(4)
  await loss(); expect(call!.getVideoLayer('t0')).toBe('low'); expect(call!.getVideoLayerPreference('t0')).toBe('auto')
  await healthy(7); await tick(0, 0); await healthy(7); expect(ws.offers).toHaveLength(2)
  await healthy(1); expect(call!.getVideoLayer('t0')).toBe('high')
  expect(onDiagnostic!.mock.calls.map(([e]) => e).filter(e => e.type === 'layer-switch').map(e => [e.trackId, e.from, e.to, e.reason])).toEqual([['t0', 'high', 'low', 'impaired-windows'], ['t0', 'low', 'high', 'healthy-windows']])
  expect(subscriptionLayers(ws)).toEqual([['t0', 'default'], ['t0', 'low'], ['t0', 'high']])
})

test('backs off failed probes to 16 and 32 healthy windows and resets after a stable high probe', async () => {
  const { ws, healthy, loss } = await adaptiveVideo()
  for (const wait of [8, 16, 32, 32]) {
    await loss(); await loss(); expect(call!.getVideoLayer('t0')).toBe('low')
    await healthy(wait - 1); expect(call!.getVideoLayer('t0')).toBe('low')
    await healthy(1); expect(call!.getVideoLayer('t0')).toBe('high')
  }
  await healthy(8); await loss(); await loss(); await healthy(8)
  expect(call!.getVideoLayer('t0')).toBe('high'); expect(ws.offers).toHaveLength(11)
})

test('returns to low and backs off when the node rejects a high probe before the first frame', async () => {
  const { ws, healthy, loss } = await adaptiveVideo()
  await loss(); await loss(); ws.answer = false; await healthy(8)
  expect(subscriptionLayers(ws).at(-1)).toEqual(['t0', 'high']); expect(call!.getVideoLayer('t0')).toBe('low')
  ws.answer = true; ws.receive({ type: 'error', id: ws.lastOfferID, reason: 'unavailable' }); await vi.advanceTimersByTimeAsync(0)
  expect(subscriptionLayers(ws).at(-1)).toEqual(['t0', 'low']); await healthy(15); expect(call!.getVideoLayer('t0')).toBe('low')
  await healthy(1); expect(call!.getVideoLayer('t0')).toBe('high')
})

test('a camera that previously decoded falls back after two no-frame windows even while RTP keeps arriving', async () => {
  const { tick, ws } = await adaptiveVideo()
  await tick(0, 14); await tick(1, 12); await tick(0, 9); await tick(1, 4)
  await tick(0, 15); expect(ws.offers).toHaveLength(1)
  await tick(0, 17); expect(call!.getVideoLayer('t0')).toBe('low')
})

test.each(['camera', 'screen'] as const)('distinguishes a halted camera from a static screen (%s)', async source => {
  const { tick } = await adaptiveVideo(source)
  await tick(0, 0); await tick(0, 0)
  expect(call!.getVideoLayer('t0')).toBe(source === 'screen' ? 'high' : 'low')
  if (source === 'screen') {
    await tick(0, 14); await tick(0, 17); expect(call!.getVideoLayer('t0')).toBe('high')
    await tick(0, 2, 0, 1); await tick(0, 2, 0, 1); expect(call!.getVideoLayer('t0')).toBe('low')
  }
})

test('manual modes suspend monitoring and auto resumes without renegotiating an unchanged high layer', async () => {
  const { ws, loss, healthy, stats } = await adaptiveVideo()
  call!.setVideoLayer('t0', 'high'); const reads = stats.mock.calls.length
  await loss(); await loss(); expect(ws.offers).toHaveLength(1); expect(stats).toHaveBeenCalledTimes(reads)
  call!.setVideoLayer('t0', 'auto'); await vi.advanceTimersByTimeAsync(0)
  await loss(); await loss(); expect(call!.getVideoLayer('t0')).toBe('low')
  call!.setVideoLayer('t0', 'low'); await healthy(10); expect(ws.offers).toHaveLength(2)
  call!.setVideoLayer('t0', 'auto'); await vi.advanceTimersByTimeAsync(0)
  expect(call!.getVideoLayer('t0')).toBe('high'); expect(call!.getVideoLayerPreference('t0')).toBe('auto')
})

test.each(['unsubscribe', 'remove', 'reconnect', 'close'])('stops the previous auto monitor on %s and discards adaptive state', async action => {
  const { ws, participants, stats, loss } = await adaptiveVideo()
  await loss(); await loss(); expect(call!.getVideoLayer('t0')).toBe('low')
  if (action === 'unsubscribe') call!.setSubscription('t0', false)
  else if (action === 'remove') ws.receive({ type: 'state', participants: [] })
  else if (action === 'reconnect') { ws.close(); ws.onclose?.() }
  else call!.close()
  const reads = stats.mock.calls.length; await vi.advanceTimersByTimeAsync(5000); expect(stats).toHaveBeenCalledTimes(reads)
  const next = action === 'reconnect' ? sockets[1]! : ws
  if (action === 'reconnect') next.joined('self', true)
  if (action === 'unsubscribe') call!.setSubscription('t0', true)
  else if (action !== 'close') next.receive({ type: 'state', participants })
  await vi.advanceTimersByTimeAsync(0); expect(call!.getVideoLayer('t0')).toBe('high')
  if (action !== 'close') expect(subscriptionLayers(next).at(-1)).toEqual(['t0', 'default'])
})

test.each(['low', 'high'] as const)('retains a manual preference when %s is the first RID announced after reconnect', async first => {
  const ws = await join({ refreshTicket: async () => ticket }, true), participants = layeredRoster().slice(0, 1)
  ws.receive({ type: 'state', participants }); call!.setVideoLayer('t0', 'low'); await vi.advanceTimersByTimeAsync(0)
  ws.close(); ws.onclose?.(); await vi.advanceTimersByTimeAsync(400)
  const next = sockets[1]!; next.joined('self', true); participants[0]!.tracks[0]!.layers = [first]
  next.receive({ type: 'state', participants }); await vi.advanceTimersByTimeAsync(0)
  expect(call!.getVideoLayerPreference('t0')).toBe('low'); expect(call!.getVideoLayer('t0')).toBe(first)
  participants[0]!.tracks[0]!.layers = ['low', 'high']; next.receive({ type: 'state', participants }); await vi.advanceTimersByTimeAsync(0)
  expect(call!.getVideoLayer('t0')).toBe('low'); expect(next.offers).toHaveLength(first === 'low' ? 1 : 2)
})

test('does not poll single-layer and audio subscriptions or restart an auto monitor after a late stats result', async () => {
  let resolve!: (stats: Map<string, unknown>) => void
  const stats = vi.spyOn(Peer.prototype, 'getStats').mockImplementation(() => new Promise(done => { resolve = done }))
  const ws = await join({}, true), participants = layeredRoster().slice(0, 3)
  participants[1]!.tracks[0]!.layers = ['high']; ws.receive({ type: 'state', participants }); await vi.advanceTimersByTimeAsync(2000)
  expect(stats).toHaveBeenCalledOnce(); call!.setSubscription('t0', false)
  resolve(new Map([['v', { type: 'inbound-rtp', framesDecoded: 0 }]])); await vi.advanceTimersByTimeAsync(10000)
  expect(stats).toHaveBeenCalledOnce(); expect(ws.offers).toHaveLength(3)
})

test.each(['camera', 'screen', 'no-vp8', 'no-rid-sdp', 'rejected-encodings', 'legacy', 'small', 'unknown-size', 'microphone'] as const)('publishes with browser and node capabilities (%s)', async scenario => {
  const source = scenario === 'camera' || scenario === 'microphone' ? scenario : 'screen'
  const track = { kind: source === 'microphone' ? 'audio' : 'video', readyState: 'live', stop: vi.fn(), getSettings: () => scenario === 'small' ? { width: 320, height: 180 } : scenario === 'unknown-size' ? {} : { width: 640, height: 360 } }
  const stream = { getTracks: () => [track] }, capture = vi.fn(async () => stream)
  vi.stubGlobal('navigator', { mediaDevices: { getDisplayMedia: capture, getUserMedia: capture } })
  const codecs = (scenario === 'no-vp8' ? ['video/H264'] : ['video/VP8', 'video/rtx', 'video/VP9']).map(mimeType => ({ mimeType }))
  vi.stubGlobal('RTCRtpSender', { getCapabilities: () => ({ codecs }) })
  const preferences = vi.fn(), create = vi.fn(), release = vi.fn()
  class SendingPeer extends EventTarget {
    iceGatheringState = 'complete'; localDescription = { sdp: '' }; layered = false
    addTransceiver(media: unknown, init: RTCRtpTransceiverInit) {
      create(media, init); this.layered = !!init.sendEncodings
      if (this.layered && scenario === 'rejected-encodings') throw Error('Unsupported encodings')
      return { setCodecPreferences: preferences }
    }
    async createOffer() { return { sdp: this.layered && scenario !== 'no-rid-sdp' ? 'a=simulcast:send low;high\r\n' : 'single' } }
    async setLocalDescription(offer: { sdp: string }) { this.localDescription = offer }
    async setRemoteDescription() {}
    close() { release() }
  }
  vi.stubGlobal('RTCPeerConnection', SendingPeer)
  const ws = await join({}, scenario !== 'legacy'); await call!.setSource(source, true)
  expect(capture).toHaveBeenCalledOnce(); expect(track.stop).not.toHaveBeenCalled()
  const layered = scenario === 'camera' || scenario === 'screen', fallback = scenario === 'rejected-encodings' || scenario === 'no-rid-sdp'
  if (layered || fallback) expect(create.mock.calls[0]![1]).toEqual({ direction: 'sendonly', streams: [stream], sendEncodings: [{ rid: 'low', scaleResolutionDownBy: 2, maxFramerate: 10, maxBitrate: 76800 }, { rid: 'high', scaleResolutionDownBy: 1 }] })
  else expect(create.mock.calls[0]![1]).not.toHaveProperty('sendEncodings')
  if (layered) expect(preferences).toHaveBeenCalledWith([{ mimeType: 'video/VP8' }, { mimeType: 'video/rtx' }])
  expect(create).toHaveBeenCalledTimes(fallback ? 2 : 1); expect(release).toHaveBeenCalledTimes(fallback ? 1 : 0)
  expect(ws.messages.filter(m => m.type === 'publish').map(m => m.sdp)).toEqual([layered ? 'a=simulcast:send low;high\r\n' : 'single'])
  await call!.setSource(source, false); expect(track.stop).toHaveBeenCalledOnce()
})

const resumable = { type: 'joined', identity: 'self', sid: 'self-session', videoLayers: true, layerSwitch: true, receptionReports: true, resume: 'secret', resumeMs: 20000 }
async function joinResumable(options: Partial<MeetingOptions> = {}) {
  const promise = joinMeeting({ ticket, ...options })
  await vi.advanceTimersByTimeAsync(0)
  const ws = sockets[0]!
  expect(ws.messages[0]).toEqual({ type: 'join', token: 'test', resumable: true })
  ws.receive(resumable); call = await promise
  return ws
}
async function breakSocket(ws: Socket, code = 1006) {
  ws.readyState = 3; ws.onclose?.({ code })
  await vi.advanceTimersByTimeAsync(0)
}

test('a broken socket resumes on a new one without a ticket, keeping media and selections', async () => {
  const refreshTicket = vi.fn(async () => ticket), onState = vi.fn(), onDiagnostic = vi.fn(), onTrack = vi.fn(), onParticipants = vi.fn()
  const ws = await joinResumable({ refreshTicket, onState, onDiagnostic, onTrack, onParticipants })
  ws.receive({ type: 'state', participants: people(2) })
  await vi.advanceTimersByTimeAsync(0)
  const held = ws.messages.filter(m => m.type === 'subscribe').map(m => m.id!)
  expect(held).toHaveLength(2)
  onParticipants.mockClear(); onState.mockClear()

  await breakSocket(ws)
  const next = sockets[1]!
  expect(next.messages).toEqual([{ type: 'resume', token: 'secret', pipes: held }])
  expect(onState.mock.calls).toEqual([['reconnecting']])
  // Changes made while away wait for the new socket.
  call!.setSubscription('t1', false)
  expect(next.messages).toHaveLength(1)
  next.receive({ type: 'resumed', pipes: held })
  next.receive({ type: 'state', participants: people(3) })
  await vi.advanceTimersByTimeAsync(0)
  expect(next.messages.slice(1).map(m => [m.type, m.id === held[1], m.track])).toEqual([['drop', true, undefined], ['subscribe', false, 't2']])
  expect(peers).toHaveLength(3)
  expect(onParticipants.mock.calls.some(([list]) => list.length === 0)).toBe(false)
  expect(onState).toHaveBeenLastCalledWith('connected')
  expect(onDiagnostic).toHaveBeenLastCalledWith(expect.objectContaining({ type: 'reconnected', resumed: true }))
  expect(refreshTicket).not.toHaveBeenCalled()

  // The token works again, and keepalives go on.
  await vi.advanceTimersByTimeAsync(20000)
  expect(next.messages.at(-1)!.type).toBe('ping')
  await breakSocket(next)
  expect(sockets[2]!.messages[0]).toMatchObject({ type: 'resume', token: 'secret' })
})

test('offers without an answer are sent again, and lost connections are renewed', async () => {
  const ws = await joinResumable()
  ws.receive({ type: 'state', participants: people(1) })
  await vi.advanceTimersByTimeAsync(0)
  const lost = ws.lastOfferID
  ws.answer = false
  ws.receive({ type: 'state', participants: people(2) })
  await vi.advanceTimersByTimeAsync(0)
  const open = ws.messages.at(-1)!
  expect(open).toMatchObject({ type: 'subscribe', track: 't1' })
  await breakSocket(ws)
  const next = sockets[1]!
  expect(next.messages[0]!.pipes).toEqual([lost])
  next.receive({ type: 'resumed', pipes: [] })
  next.receive({ type: 'state', participants: people(2) })
  expect(next.messages.slice(1)).toEqual([open])
  await vi.advanceTimersByTimeAsync(500)
  expect(next.messages.slice(2)).toMatchObject([{ type: 'subscribe', track: 't0' }])
  expect(next.messages.at(-1)!.id).not.toBe(lost)
})

test('a layer switch in flight is requested again', async () => {
  const roster = people(1); roster[0]!.tracks[0]!.layers = ['low', 'high']
  const promise = joinMeeting({ ticket }), ws = sockets[0]!
  ws.answerSwitch = true; ws.receive(resumable); call = await promise
  ws.receive({ type: 'state', participants: roster })
  await vi.advanceTimersByTimeAsync(0)
  call!.setVideoLayer('t0', 'low')
  const asked = ws.messages.at(-1)!
  expect(asked).toMatchObject({ type: 'set-layer', layer: 'low' })
  await breakSocket(ws)
  const next = sockets[1]!
  next.receive({ type: 'resumed', pipes: [asked.id] })
  expect(next.messages.at(-1)).toMatchObject({ type: 'set-layer', layer: 'low', id: asked.id, request: asked.request! + 1 })
  next.receive({ type: 'layer-changed', id: asked.id, layer: 'low', request: asked.request! + 1 })
  await vi.advanceTimersByTimeAsync(6000)
  expect(call!.getVideoLayer('t0')).toBe('low')
  expect(next.messages.some(m => m.type === 'subscribe')).toBe(false)
})

test('keeps trying while the network is down, then joins with a new ticket', async () => {
  const refreshTicket = vi.fn(async () => ticket)
  const ws = await joinResumable({ refreshTicket })
  await breakSocket(ws)
  for (let i = 1; refreshTicket.mock.calls.length === 0 && i < 40; i++) {
    const socket = sockets.at(-1)!
    // Every other attempt hangs instead of failing.
    if (i % 2) { socket.readyState = 3; socket.onclose?.({ code: 1006 }); await vi.advanceTimersByTimeAsync(2000) }
    else { await vi.advanceTimersByTimeAsync(6000); expect(socket.closed).toBe(4000) }
  }
  expect(refreshTicket).toHaveBeenCalledOnce()
  await vi.advanceTimersByTimeAsync(0)
  expect(sockets.length).toBeGreaterThan(4)
  expect(sockets.at(-1)!.messages[0]).toMatchObject({ type: 'join' })
})

test.each([
  ['the node goes away', (ws: Socket) => breakSocket(ws, 1001), 1],
  ['the node ends the connection', (ws: Socket) => breakSocket(ws, 1000), 1],
  ['the node no longer knows the call', async (ws: Socket) => {
    await breakSocket(ws); sockets[1]!.receive({ type: 'leave', reason: 'expired' })
  }, 2],
] as const)('joins with a new ticket at once when %s', async (_, end, opened) => {
  const refreshTicket = vi.fn(async () => ticket)
  const ws = await joinResumable({ refreshTicket })
  await end(ws)
  await vi.advanceTimersByTimeAsync(400)
  expect(refreshTicket).toHaveBeenCalledOnce()
  expect(sockets).toHaveLength(opened + 1)
  expect(sockets.at(-1)!.messages[0]).toMatchObject({ type: 'join' })
})

test('leaving or being removed while away ends the call', async () => {
  const onState = vi.fn(), refreshTicket = vi.fn(async () => ticket)
  await breakSocket(await joinResumable({ onState, refreshTicket }))
  sockets[1]!.receive({ type: 'leave', reason: 'removed' })
  await vi.advanceTimersByTimeAsync(30000)
  expect(onState).toHaveBeenLastCalledWith('removed')
  expect(sockets).toHaveLength(2)
  sockets.length = 0
  await breakSocket(await joinResumable({ onState, refreshTicket }))
  call!.close()
  await vi.advanceTimersByTimeAsync(30000)
  expect(onState).toHaveBeenLastCalledWith('closed')
  expect(sockets).toHaveLength(2)
  expect(refreshTicket).not.toHaveBeenCalled()
})

const voices = [{ identity: 'a', sid: 'a-sid', name: '', tracks: [{ id: 'a-mic', source: 'microphone' as const }] }]
const level = (peer: Peer, type: string, audioLevel: number) => {
  peer.getStats = async () => new Map([['audio', { type, kind: 'audio', audioLevel }]])
}

test('reports speakers by sid at once and keeps them through short pauses', async () => {
  const onSpeaking = vi.fn()
  const ws = await join({ onSpeaking })
  ws.receive({ type: 'state', participants: voices })
  await vi.advanceTimersByTimeAsync(0)
  peers[0]!.change('connected'); level(peers[0]!, 'inbound-rtp', 0.3)
  await vi.advanceTimersByTimeAsync(500)
  expect(onSpeaking.mock.calls).toEqual([[['a-sid']]])
  level(peers[0]!, 'inbound-rtp', 0)
  await vi.advanceTimersByTimeAsync(400)
  expect(onSpeaking).toHaveBeenCalledTimes(1)
  await vi.advanceTimersByTimeAsync(800)
  expect(onSpeaking.mock.calls.slice(1)).toEqual([[[]]])
})

test.each(['unpublish', 'disconnect', 'leave'])('a speaker is gone at once after %s', async action => {
  const onSpeaking = vi.fn()
  const ws = await join({ onSpeaking })
  ws.receive({ type: 'state', participants: voices })
  await vi.advanceTimersByTimeAsync(0)
  peers[0]!.change('connected'); level(peers[0]!, 'inbound-rtp', 0.3)
  await vi.advanceTimersByTimeAsync(500)
  if (action === 'unpublish') ws.receive({ type: 'state', participants: [] })
  else if (action === 'disconnect') peers[0]!.change('disconnected')
  else call!.close()
  expect(onSpeaking.mock.calls).toEqual([[['a-sid']], [[]]])
})

test('includes the own microphone', async () => {
  const stop = vi.fn(), onSpeaking = vi.fn()
  vi.stubGlobal('navigator', { mediaDevices: { getUserMedia: async () => ({ getTracks: () => [{ kind: 'audio', readyState: 'live', stop }] }) } })
  await join({ onSpeaking })
  await call!.setSource('microphone', true)
  peers[0]!.change('connected'); level(peers[0]!, 'media-source', 0.3)
  await vi.advanceTimersByTimeAsync(500)
  await call!.setSource('microphone', false)
  expect(onSpeaking.mock.calls).toEqual([[['self-session']], [[]]])
  expect(stop).toHaveBeenCalled()
})

test('does not measure levels when nobody asks for speakers', async () => {
  const ws = await join({})
  ws.receive({ type: 'state', participants: voices })
  await vi.advanceTimersByTimeAsync(0)
  const stats = vi.spyOn(peers[0]!, 'getStats')
  peers[0]!.change('connected')
  await vi.advanceTimersByTimeAsync(2000)
  expect(stats).not.toHaveBeenCalled()
})
