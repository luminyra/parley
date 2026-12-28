import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { type TicketResponse, ticketRefresher, VoiceCall } from '../src/index.ts'
import { assertTicket } from '../src/session.ts'

// 用真正的 voice.js，只替换浏览器的媒体和网络接口。真实媒体在 e2e 里验证。
class FakeTrack extends EventTarget {
  enabled = true
  readyState = 'live'
  stop() {
    this.readyState = 'ended'
  }
}
class FakeStream {
  tracks: FakeTrack[]
  constructor(tracks: FakeTrack[] = [new FakeTrack()]) {
    this.tracks = tracks
  }
  getTracks = () => this.tracks
  getAudioTracks = () => this.tracks
}
class FakePeer {
  connectionState = 'new'
  iceGatheringState = 'complete'
  localDescription = { sdp: 'offer' }
  onconnectionstatechange?: () => void
  addTrack() {}
  async createOffer() {}
  async setLocalDescription() {}
  async setRemoteDescription() {
    this.connectionState = 'connected'
    this.onconnectionstatechange?.()
  }
  async getStats() {
    return new Map()
  }
  close() {}
}
let sockets: FakeSocket[] = []
class FakeSocket {
  sent: { type: string; token: string }[] = []
  onopen?: () => void
  onclose?: () => void
  onmessage?: (e: { data: string }) => void
  constructor() {
    sockets.push(this)
    queueMicrotask(() => this.onopen?.())
  }
  send(data: string) {
    this.sent.push(JSON.parse(data))
  }
  close() {}
  receive(message: object) {
    return act(async () => {
      this.onmessage?.({ data: JSON.stringify(message) })
      await vi.advanceTimersByTimeAsync(0)
    })
  }
}
class FakeAudioContext {
  output = new FakeStream()
  createMediaStreamDestination = () => ({ stream: this.output })
  createMediaStreamSource = () => ({ connect() {}, disconnect() {} })
  resume = async () => {}
  close = async () => {}
}

const ticket = (token = 'one'): TicketResponse => ({
  protocol: 'parley-rtc.v1',
  url: 'wss://rtc.test/rtc/v1',
  token,
})
const getUserMedia = vi.fn<() => Promise<FakeStream>>()
const status = () => screen.getByTestId('parley-status').textContent
const notice = () => screen.getByTestId('parley-notice').textContent
const phase = () => screen.getByTestId('parley-call').dataset.phase
const pass = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const press = async (name: string) => {
  fireEvent.click(screen.getByRole('button', { name }))
  await pass()
}
const socket = () => sockets.at(-1) as FakeSocket
const answer = (microphone = true) => socket().receive({ type: 'answer', sdp: 'a', microphone })

beforeEach(() => {
  vi.useFakeTimers()
  sockets = []
  getUserMedia.mockReset().mockImplementation(async () => new FakeStream())
  vi.stubGlobal('RTCPeerConnection', FakePeer)
  vi.stubGlobal('WebSocket', FakeSocket)
  vi.stubGlobal('AudioContext', FakeAudioContext)
  vi.stubGlobal('MediaStream', FakeStream)
  Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: { getUserMedia } })
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

async function connected(props: Partial<Parameters<typeof VoiceCall>[0]> = {}) {
  const getTicket = vi.fn(async () => ticket())
  render(<VoiceCall getTicket={getTicket} {...props} />)
  await press('加入')
  await answer()
  expect(status()).toBe('通话中')
  return getTicket
}

test('等候放行后领票入会，默认静音且不碰麦克风', async () => {
  const replies: TicketResponse[] = [{ state: 'waiting' }, { state: 'syncing' }, ticket('admitted')]
  render(<VoiceCall getTicket={async () => replies.shift() as TicketResponse} />)
  expect(status()).toBe('准备加入')
  await press('加入')
  expect(status()).toBe('等待主持人准许入会')
  await pass(5000)
  expect(sockets).toHaveLength(0)
  await pass(1000)
  expect(socket().sent[0]).toMatchObject({ type: 'offer', token: 'admitted' })
  await answer()
  expect(status()).toBe('通话中')
  expect(screen.getByTestId('parley-muted')).toBeTruthy()
  expect(getUserMedia).not.toHaveBeenCalled()
})

test('禁麦立刻释放设备；解除后必须本人重新开麦', async () => {
  const mic = new FakeStream()
  getUserMedia.mockResolvedValueOnce(mic)
  await connected()
  await press('解除静音')
  expect(screen.getByRole('button', { name: '静音' })).toBeTruthy()

  await socket().receive({ type: 'permissions', microphone: false })
  expect(mic.tracks[0]?.readyState).toBe('ended')
  expect(notice()).toBe('主持人已将你静音')
  expect(screen.getByRole('button', { name: '解除静音' })).toHaveProperty('disabled', true)

  await socket().receive({ type: 'permissions', microphone: true })
  expect(notice()).toContain('需要你自己解除静音')
  expect(getUserMedia).toHaveBeenCalledTimes(1)
  await press('解除静音')
  expect(getUserMedia).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('button', { name: '静音' })).toBeTruthy()
})

test('授权弹窗期间被禁麦又解除，迟到的授权不会开麦', async () => {
  const mic = new FakeStream()
  const grant = Promise.withResolvers<FakeStream>()
  getUserMedia.mockReturnValueOnce(grant.promise)
  await connected()
  await press('解除静音')
  await socket().receive({ type: 'permissions', microphone: false })
  await socket().receive({ type: 'permissions', microphone: true })
  grant.resolve(mic)
  await pass()
  expect(mic.tracks[0]?.readyState).toBe('ended')
  expect(screen.getByRole('button', { name: '解除静音' })).toBeTruthy()
})

test('没有麦克风权限仍能旁听', async () => {
  getUserMedia.mockRejectedValueOnce(new DOMException('no', 'NotAllowedError'))
  await connected()
  await press('解除静音')
  expect(notice()).toBe('请在设置中允许使用麦克风')
  expect(status()).toBe('通话中')
})

test.each([
  ['removed', '你已被移出会议', false],
  ['ended', '会议已结束', false],
  ['replaced', '已在其他设备加入', true],
])('%s 是终态，不重连也不离会', async (reason, text, rejoin) => {
  const onLeave = vi.fn(async () => {})
  const getTicket = await connected({ onLeave })
  await socket().receive({ type: 'leave', reason })
  await pass(60_000)
  expect(status()).toBe(text)
  expect(getTicket).toHaveBeenCalledTimes(1)
  expect(onLeave).not.toHaveBeenCalled()
  expect(!!screen.queryByRole('button', { name: '重新加入' })).toBe(rejoin)
})

test('断线后重新领票，期间保持本人的开麦选择', async () => {
  const getTicket = vi.fn(async () => ticket(`t${getTicket.mock.calls.length}`))
  render(<VoiceCall getTicket={getTicket} />)
  await press('加入')
  await answer()
  await press('解除静音')
  await act(async () => socket().onclose?.())
  expect(status()).toBe('正在重新连接')
  await pass(1000)
  expect(sockets).toHaveLength(2)
  expect(socket().sent[0]?.token).toBe('t2')
  await answer()
  expect(status()).toBe('通话中')
  expect(screen.getByRole('button', { name: '静音' })).toBeTruthy()
})

test('重连时业务后端拒绝，按终态处理', async () => {
  const getTicket = await connected()
  getTicket.mockRejectedValue(Object.assign(Error(), { reason: 'removed' }))
  await act(async () => socket().onclose?.())
  await pass(1000)
  expect(status()).toBe('你已被移出会议')
})

test('还没入会就被拒绝，不说成被移出', async () => {
  const refused = async () => {
    throw Object.assign(Error(), { reason: 'removed' })
  }
  render(<VoiceCall getTicket={refused} />)
  await press('加入')
  expect(status()).toBe('会议已结束或你没有加入权限')
  expect(screen.queryByRole('button')).toBeNull()
})

test('离开归还席位，卸载只断开媒体', async () => {
  const onLeave = vi.fn(async () => {
    throw Error('offline')
  })
  await connected({ onLeave })
  await press('离开会议')
  expect(status()).toBe('已离开，但未能通知会议服务')
  expect(onLeave).toHaveBeenCalledTimes(1)
  cleanup()

  const kept = vi.fn(async () => {})
  await connected({ onLeave: kept })
  cleanup()
  expect(kept).not.toHaveBeenCalled()
})

test('结束会议要确认，失败可重试，成功后等节点通知', async () => {
  const onEnd = vi.fn(async () => {}).mockRejectedValueOnce(Error('offline'))
  await connected({ onEnd })
  await press('结束会议')
  expect(onEnd).not.toHaveBeenCalled()
  await press('结束会议')
  expect(screen.getByText('未能结束会议，请重试')).toBeTruthy()
  await press('结束会议')
  expect(onEnd).toHaveBeenCalledTimes(2)
  expect(phase()).toBe('connected')
  await socket().receive({ type: 'leave', reason: 'ended' })
  expect(status()).toBe('会议已结束')
})

test('只接受 parley-rtc.v1 和安全的信令地址', () => {
  const bad = (patch: object) => () => assertTicket({ ...ticket(), ...patch } as TicketResponse)
  expect(bad({ protocol: 'livekit' })).toThrow()
  expect(bad({ url: 'ws://rtc.test/rtc/v1' })).toThrow()
  expect(bad({ url: 'wss://rtc.test/rtc/v1?token=x' })).toThrow()
  expect(bad({ token: '' })).toThrow()
  expect(bad({ url: 'ws://127.0.0.1:7880/rtc/v1' })).not.toThrow()
  expect(() => ticketRefresher('https://other.test/ticket')).toThrow()
})
