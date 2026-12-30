import { execFileSync } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import {
  type APIRequestContext,
  type Browser,
  chromium,
  _electron as electron,
  expect,
  type Page,
  test,
} from '@playwright/test'

// Chromium 的假麦克风每秒「哔」一声。真的编码、经节点转发、在对端解码，不碰真实设备和扬声器。
const FAKE_MIC = '--use-fake-device-for-media-stream'

declare global {
  interface Window {
    peers: RTCPeerConnection[]
    sockets: WebSocket[]
  }
}

/** 只在测试页里留下连接，用来读统计和模拟断线。 */
const spy = () => {
  window.peers = []
  window.sockets = []
  window.RTCPeerConnection = class extends RTCPeerConnection {
    constructor(config?: RTCConfiguration) {
      super(config)
      window.peers.push(this)
    }
  }
  window.WebSocket = class extends WebSocket {
    constructor(url: string | URL) {
      super(url)
      window.sockets.push(this)
    }
  }
}

const received = (page: Page) =>
  page.evaluate(async () => {
    const result = { packets: 0, energy: 0, codec: '' }
    const stats = await window.peers.at(-1)?.getStats()
    for (const item of stats?.values() ?? [])
      if (item.type === 'inbound-rtp' && item.kind === 'audio') {
        result.packets = item.packetsReceived
        result.energy = item.totalAudioEnergy ?? 0
        result.codec = stats?.get(item.codecId)?.mimeType ?? ''
      }
    return result
  })

/** 解码后的声音能量在增长，而且播放元素真的在走。 */
async function hears(page: Page) {
  const { energy } = await received(page)
  await expect.poll(async () => (await received(page)).energy).toBeGreaterThan(energy + 0.0001)
  expect((await received(page)).codec).toBe('audio/opus')
  expect(
    await page.getByTestId('parley-audio').evaluate((el: HTMLAudioElement) => !el.paused),
  ).toBe(true)
}

async function hearsNothing(page: Page) {
  await page.waitForTimeout(500)
  const before = await received(page)
  await page.waitForTimeout(1500)
  expect((await received(page)).packets).toBe(before.packets)
}

const press = (page: Page, name: string) =>
  page.getByRole('button', { name, exact: true }).click()
const status = (page: Page) => page.getByTestId('parley-status')

let browser: Browser
test.beforeAll(async () => {
  // 用本机 Chrome：Playwright 默认的 headless shell 不支持授权后的 getUserMedia。
  // 装在别处时用 PARLEY_TEST_CHROME 指定，与仓库的媒体测试相同。
  const executablePath = process.env.PARLEY_TEST_CHROME
  browser = await chromium.launch({
    ...(executablePath ? { executablePath } : { channel: 'chrome' }),
    args: [FAKE_MIC],
  })
})
test.afterAll(() => browser.close())

async function meeting(request: APIRequestContext) {
  return (await (await request.post('/api/meetings')).json()) as { host: string; guest: string }
}

async function open(hash: string, microphone = true) {
  const context = await browser.newContext({
    baseURL: test.info().project.use.baseURL,
    locale: 'zh-CN',
    permissions: microphone ? ['microphone'] : [],
  })
  const page = await context.newPage()
  await page.addInitScript(spy)
  await page.goto(`/#${hash}`)
  return page
}

async function joinBoth(host: Page, guest: Page) {
  await press(host, '加入')
  await expect(status(host)).toHaveText('通话中')
  await press(guest, '加入')
  await expect(status(guest)).toHaveText('等待主持人准许入会')
  await press(host, '准许入会')
  await expect(status(guest)).toHaveText('通话中')
}

test('两个网页：双向出声、禁麦、断线续票、移出', async ({ request }) => {
  const keys = await meeting(request)
  const host = await open(`host=${keys.host}`)
  const guest = await open(`guest=${keys.guest}`)
  const leaked: string[] = []
  let tickets = 0
  for (const page of [host, guest])
    page.on('response', async (r) => {
      if (page === guest && r.url().endsWith('/api/ticket')) tickets++
      const body = await r.text().catch(() => '')
      if (body.includes('parley_sk_')) leaked.push(r.url())
    })

  await joinBoth(host, guest)
  await press(host, '解除静音')
  await press(guest, '解除静音')
  await hears(host)
  await hears(guest)

  await press(host, '全场禁麦')
  await expect(guest.getByTestId('parley-notice')).toHaveText('主持人已将你静音')
  await expect(guest.getByRole('button', { name: '解除静音' })).toBeDisabled()
  await hearsNothing(host)
  await hears(guest)

  // 断开信令：换新票、新连接，禁麦仍有效。
  const before = tickets
  await guest.evaluate(() => window.sockets.at(-1)?.close())
  await expect.poll(() => guest.evaluate(() => window.peers.length)).toBe(2)
  await expect(status(guest)).toHaveText('通话中')
  expect(tickets).toBeGreaterThan(before)
  await expect(guest.getByTestId('parley-notice')).toHaveText('主持人已将你静音')

  await press(host, '解除全场禁麦')
  await expect(guest.getByTestId('parley-notice')).toContainText('需要你自己解除静音')
  await expect(guest.getByTestId('parley-muted')).toBeVisible()
  await press(guest, '解除静音')
  await hears(host)

  await press(host, '移出')
  await expect(status(guest)).toHaveText('你已被移出会议')
  await expect(guest.getByRole('button', { name: '重新加入' })).toHaveCount(0)
  expect(leaked).toEqual([])
})

test('没有麦克风权限也能听；换设备加入会替换旧连接；结束后双方退出', async ({ request }) => {
  const keys = await meeting(request)
  const host = await open(`host=${keys.host}`)
  const guest = await open(`guest=${keys.guest}`, false)
  await joinBoth(host, guest)
  await press(host, '解除静音')
  await hears(guest)
  await press(guest, '解除静音')
  await expect(guest.getByTestId('parley-notice')).toHaveText('请在设置中允许使用麦克风')
  await expect(status(guest)).toHaveText('通话中')

  const other = await open(`guest=${keys.guest}`)
  await press(other, '加入')
  await expect(status(guest)).toHaveText('已在其他设备加入')
  await expect(status(other)).toHaveText('通话中')
  await hears(other)

  await press(host, '结束会议')
  await press(host, '结束会议')
  for (const page of [host, other]) await expect(status(page)).toHaveText('会议已结束')
})

test('Electron 与网页双向出声，权限只给麦克风', async ({ request, baseURL }) => {
  const keys = await meeting(request)
  const host = await open(`host=${keys.host}`)
  const data = await mkdtemp(join(tmpdir(), 'parley-electron-'))
  const installed = createRequire(import.meta.url)('electron') as string
  let executablePath = installed
  if (process.platform === 'darwin') {
    // 标成后台应用的副本，测试时不闪程序坞图标。
    const copy = join(data, 'Electron.app')
    execFileSync('cp', ['-Rc', resolve(installed, '../../..'), copy])
    const plist = join(copy, 'Contents/Info.plist')
    execFileSync('plutil', ['-insert', 'LSUIElement', '-bool', 'YES', plist])
    executablePath = join(copy, 'Contents/MacOS/Electron')
  }
  const app = await electron.launch({
    executablePath,
    args: [
      resolve(import.meta.dirname, '../demo/electron/main.ts'),
      `--user-data-dir=${join(data, 'profile')}`,
      '--use-mock-keychain',
      FAKE_MIC,
    ],
    env: {
      ...(process.env as Record<string, string>),
      PARLEY_DEMO: baseURL as string,
      PARLEY_DEMO_HIDDEN: '1',
      PARLEY_DEMO_ENTRY: `#guest=${keys.guest}`,
    },
  })
  try {
    // 不弹真的系统授权框，只记录有没有问。
    await app.evaluate(({ systemPreferences }) => {
      const asked: string[] = []
      Object.assign(globalThis, { asked })
      systemPreferences.askForMediaAccess = async (kind) => {
        asked.push(kind)
        return true
      }
    })
    const guest = await app.firstWindow()
    await guest.addInitScript(spy)
    await guest.reload()
    await joinBoth(host, guest)
    await press(host, '解除静音')
    await press(guest, '解除静音')
    await expect(guest.getByRole('button', { name: '静音', exact: true })).toBeVisible()
    await hears(guest)
    await hears(host)
    if (process.platform === 'darwin')
      expect(await app.evaluate(() => (globalThis as unknown as { asked: string[] }).asked)).toEqual(
        ['microphone'],
      )
    const camera = await guest.evaluate(() =>
      navigator.mediaDevices.getUserMedia({ video: true }).then(
        () => 'granted',
        (e: Error) => e.name,
      ),
    )
    expect(camera).toBe('NotAllowedError')
    await press(guest, '离开会议')
    await expect(status(guest)).toHaveText('已离开')
    await expect(host.getByTestId('guest-state')).toContainText('waiting')
  } finally {
    await app.close()
    await rm(data, { recursive: true, force: true })
  }
})
