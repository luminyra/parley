import type { WebContents } from 'electron'
import { expect, test, vi } from 'vitest'
import { microphonePermissions } from '../src/electron.ts'

const origin = 'app://parley'
const contents = { getURL: () => 'app://parley/' } as WebContents

function ask(options: { platform?: NodeJS.Platform; granted?: boolean; details?: object }) {
  const askForMediaAccess = vi.fn(async () => options.granted ?? true)
  const { request } = microphonePermissions({
    origin,
    systemPreferences: { askForMediaAccess },
    platform: options.platform ?? 'darwin',
  })
  const details = {
    requestingUrl: 'app://parley/',
    isMainFrame: true,
    mediaTypes: ['audio'],
    ...options.details,
  }
  const result = new Promise<boolean>((done) =>
    request(contents, 'media', done, details as Parameters<typeof request>[3]),
  )
  return { result, askForMediaAccess }
}

test('自己的页面要麦克风：macOS 以系统授权为准，其他平台直接给', async () => {
  expect(await ask({ granted: true }).result).toBe(true)
  expect(await ask({ granted: false }).result).toBe(false)
  const windows = ask({ platform: 'win32' })
  expect(await windows.result).toBe(true)
  expect(windows.askForMediaAccess).not.toHaveBeenCalled()
})

test.each([
  ['摄像头', { mediaTypes: ['video'] }],
  ['同时要摄像头', { mediaTypes: ['audio', 'video'] }],
  ['子框架', { isMainFrame: false }],
  ['别的来源', { requestingUrl: 'app://parley.evil/' }],
])('%s 一律拒绝，也不弹系统框', async (_, details) => {
  const { result, askForMediaAccess } = ask({ details })
  expect(await result).toBe(false)
  expect(askForMediaAccess).not.toHaveBeenCalled()
})
