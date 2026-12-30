/** Browser media helpers shared by meeting and voice integrations. */

export type MediaDeviceKind = 'audioinput' | 'videoinput' | 'audiooutput'
export type MeetingCaptureSource = 'microphone' | 'camera' | 'screen'

export interface ParleyMediaDevice {
  readonly deviceId: string
  readonly groupId: string
  readonly kind: MediaDeviceKind
  readonly label: string
}

export interface MediaPermissionState {
  readonly microphone: PermissionState | 'unsupported'
  readonly camera: PermissionState | 'unsupported'
}

function mediaDevices(): MediaDevices {
  if (typeof navigator === 'undefined' || !navigator.mediaDevices)
    throw new Error('Media capture requires a secure browser context')
  return navigator.mediaDevices
}

/** Read browser permission state without opening a capture prompt. */
export async function getMediaPermissionState(): Promise<MediaPermissionState> {
  if (typeof navigator === 'undefined' || !navigator.permissions)
    return { microphone: 'unsupported', camera: 'unsupported' }
  const read = async (name: PermissionName): Promise<PermissionState | 'unsupported'> => {
    try { return (await navigator.permissions.query({ name } as PermissionDescriptor)).state }
    catch { return 'unsupported' }
  }
  const [microphone, camera] = await Promise.all([read('microphone'), read('camera')])
  return { microphone, camera }
}

/** Enumerate input and output devices after the browser has granted access. */
export async function listMediaDevices(): Promise<ParleyMediaDevice[]> {
  return (await mediaDevices().enumerateDevices())
    .filter((device): device is MediaDeviceInfo & { kind: MediaDeviceKind } =>
      device.kind === 'audioinput' || device.kind === 'videoinput' || device.kind === 'audiooutput')
    .map(device => ({ deviceId: device.deviceId, groupId: device.groupId, kind: device.kind, label: device.label }))
}

/**
 * Request a single capture stream. The meeting connection owns the stream after
 * it is passed to `onLocalTrack`, so callers should stop it when leaving.
 */
export function requestMedia(source: MeetingCaptureSource, deviceId?: string): Promise<MediaStream> {
  const devices = mediaDevices()
  if (source === 'screen') {
    if (!devices.getDisplayMedia) throw new Error('Screen capture is unavailable')
    return devices.getDisplayMedia({ video: true, audio: false })
  }
  const selected = deviceId ? { deviceId: { exact: deviceId } } : {}
  return devices.getUserMedia(source === 'microphone'
    ? { audio: selected }
    : { video: { ...selected, width: { ideal: 640 }, height: { ideal: 360 }, frameRate: { ideal: 20 } } })
}

/**
 * Switch the selected input on an active local stream. The WebRTC sender keeps
 * the same track, so this works without renegotiating the meeting.
 */
export async function switchMediaDevice(
  stream: MediaStream,
  source: Exclude<MeetingCaptureSource, 'screen'>,
  deviceId: string,
): Promise<void> {
  const kind = source === 'microphone' ? 'audio' : 'video'
  const track = stream.getTracks().find(candidate => candidate.kind === kind)
  if (!track) throw new Error(`No active ${source} track`)
  await track.applyConstraints({ deviceId: { exact: deviceId } })
}

/** Stop all tracks owned by a local capture stream. */
export function stopMediaStream(stream: MediaStream | null | undefined): void {
  stream?.getTracks().forEach(track => track.stop())
}

/** Emit the initial list and the latest device change. Stop on abort or unsubscribe. */
export function watchMediaDevices(
  onChange: (devices: ParleyMediaDevice[]) => void,
  onError: (error: unknown) => void,
  signal?: AbortSignal,
): () => void {
  if (signal?.aborted) return () => {}
  const devices = mediaDevices()
  let generation = 0
  function refresh() {
    const revision = ++generation
    void listMediaDevices().then(
      list => { if (revision === generation) onChange(list) },
      error => { if (revision === generation) onError(error) },
    )
  }
  function stop() {
    ++generation
    devices.removeEventListener('devicechange', refresh)
    signal?.removeEventListener('abort', stop)
  }
  devices.addEventListener('devicechange', refresh)
  signal?.addEventListener('abort', stop, { once: true })
  refresh()
  return stop
}

/** Return false when only the system output is available. Permission errors propagate. */
export async function setAudioOutput(element: HTMLMediaElement, deviceId = ''): Promise<boolean> {
  if (typeof element.setSinkId !== 'function') return false
  await element.setSinkId(deviceId)
  return true
}
