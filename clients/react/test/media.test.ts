import { afterEach, expect, test, vi } from 'vitest'
import { setAudioOutput, watchMediaDevices } from '../src/media.ts'
import { planMeetingSubscriptions, type MeetingParticipant } from '../src/meeting.ts'

afterEach(() => vi.unstubAllGlobals())

test('device changes discard slow results and clean up on abort', async () => {
  const first = Promise.withResolvers<MediaDeviceInfo[]>()
  const last = Promise.withResolvers<MediaDeviceInfo[]>()
  const enumerateDevices = vi.fn().mockReturnValueOnce(first.promise)
    .mockResolvedValueOnce([{ deviceId: 'new', kind: 'audioinput' }])
    .mockRejectedValueOnce(new Error('unavailable')).mockReturnValueOnce(last.promise)
  const mediaDevices = Object.assign(new EventTarget(), { enumerateDevices })
  vi.stubGlobal('navigator', { mediaDevices })
  const changed = vi.fn(), failed = vi.fn(), controller = new AbortController()
  const stop = watchMediaDevices(changed, failed, controller.signal)
  const refresh = () => mediaDevices.dispatchEvent(new Event('devicechange'))
  refresh()
  await vi.waitFor(() => expect(changed).toHaveBeenCalledWith([expect.objectContaining({ deviceId: 'new' })]))
  first.resolve([])
  refresh()
  await vi.waitFor(() => expect(failed).toHaveBeenCalledTimes(1))
  refresh()
  controller.abort()
  refresh()
  last.resolve([])
  await new Promise(resolve => setTimeout(resolve, 0))
  stop()
  expect(enumerateDevices).toHaveBeenCalledTimes(4)
  expect(changed).toHaveBeenCalledTimes(1)
  expect(watchMediaDevices(changed, failed, controller.signal)).toBeTypeOf('function')
  expect(enumerateDevices).toHaveBeenCalledTimes(4)
})

test('output support and permission failures', async () => {
  expect(await setAudioOutput({} as HTMLMediaElement)).toBe(false)
  const setSinkId = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error('denied'))
  const audio = { setSinkId } as unknown as HTMLMediaElement
  expect(await setAudioOutput(audio, 'headset')).toBe(true)
  expect(setSinkId).toHaveBeenCalledWith('headset')
  await expect(setAudioOutput(audio)).rejects.toThrow('denied')
})

test('selection skips self and updates only changed remote tracks', () => {
  const members: MeetingParticipant[] = [
    { identity: 'me', name: '', sid: 'b', tracks: [{ id: 'own', source: 'microphone' }] },
    { identity: 'alice', name: '', sid: 'a', tracks: [
      { id: 'mic', source: 'microphone' }, { id: 'cam', source: 'camera' }, { id: 'share', source: 'screen' },
    ] },
  ]
  const first = planMeetingSubscriptions(members, 'me', new Set(), new Set(['mic', 'gone']))
  expect(first.subscribe).toEqual(['share'])
  expect(first.unsubscribe).toEqual(['gone'])
  const next = planMeetingSubscriptions(members, 'me', new Set(['alice']), first.desired)
  expect(next.subscribe).toEqual(['cam'])
  expect(next.unsubscribe).toEqual([])
  expect(planMeetingSubscriptions(members, 'me', new Set(), next.desired).unsubscribe).toEqual(['cam'])
})
