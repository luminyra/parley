import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, test, vi } from 'vitest'
import { MeetingCall } from '../src/meeting-call.tsx'
import { joinMeeting, type MeetingOptions, type VideoLayerPreference } from '../src/meeting.ts'

vi.mock('../src/meeting.ts', () => ({ joinMeeting: vi.fn() }))
afterEach(cleanup)

test('only mounts the changed quality control when one member toggles sharing in a 100-seat roster', async () => {
  let events!: MeetingOptions
  const preference = vi.fn(() => 'auto' as const)
  vi.mocked(joinMeeting).mockImplementation(async options => {
    events = options; options.onState?.('connected')
    return { identity: '0', close() {}, async setSource() {}, setSubscription() {}, getVideoLayer: () => 'high', getVideoLayerPreference: preference, setVideoLayer() {} }
  })
  render(<MeetingCall getTicket={async () => ({ protocol: 'parley-rtc.v2', url: 'wss://rtc.test/rtc/v2', token: 'test' })} />)
  await act(async () => { fireEvent.click(screen.getByRole('button', { name: '加入会议' })) })
  const snapshot = (sharing: boolean) => Array.from({ length: 100 }, (_, i) => ({ identity: String(i), sid: 's' + i, name: '成员 ' + i,
    tracks: [{ id: 'cam' + i, source: 'camera' as const, layers: ['low' as const, 'high' as const] },
      ...(i === 1 && sharing ? [{ id: 'slides', source: 'screen' as const, layers: ['low' as const, 'high' as const] }] : [])],
  }))
  act(() => events.onParticipants?.(snapshot(false)))
  expect(preference).toHaveBeenCalledTimes(99); preference.mockClear()
  const times = []
  for (let i = 0; i < 40; i++) {
    const people = snapshot(i % 2 === 0), start = performance.now()
    act(() => events.onParticipants?.(people)); times.push(performance.now() - start)
  }
  if (process.env.PARLEY_RENDER_BENCH) {
    times.sort((a, b) => a - b)
    console.info(JSON.stringify({ snapshots: times.length, qualityRenders: preference.mock.calls.length, medianMs: times[19], p95Ms: times[37] }))
  }
  expect(screen.getAllByRole('combobox')).toHaveLength(99)
  expect(preference).toHaveBeenCalledTimes(20)
  expect(preference.mock.calls.flat()).toEqual(Array(20).fill('slides'))
})

test('a new media tile does not revisit an unchanged participant list', async () => {
  let events!: MeetingOptions
  vi.mocked(joinMeeting).mockImplementation(async options => {
    events = options; options.onState?.('connected')
    return { identity: 'self', close() {}, async setSource() {}, setSubscription() {}, getVideoLayer() { return 'high' }, getVideoLayerPreference() { return 'auto' }, setVideoLayer() {} }
  })
  render(<MeetingCall getTicket={async () => ({ protocol: 'parley-rtc.v2', url: 'wss://rtc.test/rtc/v2', token: 'test' })} />)
  await act(async () => { fireEvent.click(screen.getByRole('button', { name: '加入会议' })) })
  let reads = 0
  const participants = Array.from({ length: 128 }, (_, i) => ({ identity: String(i), sid: 's' + i,
    get name() { reads++; return '成员 ' + i }, tracks: [],
  }))
  act(() => events.onParticipants?.(participants))
  expect(screen.getAllByRole('listitem')).toHaveLength(128)
  reads = 0
  const stream = new MediaStream()
  act(() => events.onTrack?.({ identity: '1', id: 'one', source: 'camera', stream }))
  expect(screen.getByText('1 · 摄像头')).toBeTruthy()
  expect(reads).toBe(0)
  act(() => events.onParticipants?.(participants.slice(1)))
  expect(screen.getAllByRole('listitem')).toHaveLength(127)
})

test('chooses camera and screen quality independently for layered remote videos', async () => {
  let events!: MeetingOptions
  const preferences = new Map<string, VideoLayerPreference>(), setVideoLayer = vi.fn((id: string, layer: VideoLayerPreference) => {
    preferences.set(id, layer)
  })
  vi.mocked(joinMeeting).mockImplementation(async options => {
    events = options; options.onState?.('connected')
    return { identity: 'self', close() {}, async setSource() {}, setSubscription() {}, getVideoLayer: () => 'high', getVideoLayerPreference: id => preferences.get(id) ?? 'auto', setVideoLayer }
  })
  render(<MeetingCall getTicket={async () => ({ protocol: 'parley-rtc.v2', url: 'wss://rtc.test/rtc/v2', token: 'test' })} />)
  await act(async () => { fireEvent.click(screen.getByRole('button', { name: '加入会议' })) })
  const layers: ('low' | 'high')[] = ['low', 'high']
  act(() => events.onParticipants?.([
    { identity: 'self', sid: 'me', name: '', tracks: [{ id: 'local', source: 'camera', layers }] },
    { identity: 'peer', sid: 'other', name: '小林', tracks: [{ id: 'cam', source: 'camera', layers }, { id: 'slides', source: 'screen', layers },
      { id: 'mic', source: 'microphone' }, { id: 'legacy', source: 'camera' }] },
  ]))
  const camera = screen.getByRole<HTMLSelectElement>('combobox', { name: '小林的摄像头画质' })
  const slides = screen.getByRole<HTMLSelectElement>('combobox', { name: '小林的屏幕共享画质' })
  expect(screen.getAllByRole('combobox')).toHaveLength(2)
  fireEvent.change(slides, { target: { value: 'low' } })
  expect(setVideoLayer).toHaveBeenCalledWith('slides', 'low'); expect(slides.value).toBe('low'); expect(camera.value).toBe('auto')
  fireEvent.change(slides, { target: { value: 'auto' } }); expect(setVideoLayer).toHaveBeenCalledWith('slides', 'auto')
  act(() => events.onParticipants?.([{ identity: 'peer', sid: 'other', name: '小林', tracks: [{ id: 'slides', source: 'screen', layers: ['high'] }] }]))
  expect(screen.queryByRole('combobox')).toBeNull()
})
