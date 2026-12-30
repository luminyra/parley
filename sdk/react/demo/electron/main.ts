// 最小 Electron 接入：同一份页面和组件，从 app:// 加载。
import { readFile } from 'node:fs/promises'
import { extname, resolve } from 'node:path'
import { app, BrowserWindow, net, protocol, session, systemPreferences } from 'electron'
import { connectAsNativeClient, guardMicrophone } from '../../src/electron.ts'

const ORIGIN = 'app://parley'
const BACKEND = process.env.PARLEY_DEMO ?? 'http://127.0.0.1:7890'
const SIGNAL = `${BACKEND.replace(/^http/, 'ws')}/rtc/v1`
const PAGES = resolve(import.meta.dirname, '../../demo-dist')
const TYPES: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript',
  '.css': 'text/css',
}
const POLICY = [
  "default-src 'none'",
  "script-src 'self'",
  "style-src 'self'",
  'img-src data:',
  `connect-src 'self' ${SIGNAL}`,
].join('; ')

protocol.registerSchemesAsPrivileged([
  { scheme: 'app', privileges: { standard: true, secure: true, supportFetchAPI: true } },
])

app.on('web-contents-created', (_, contents) => {
  contents.on('will-navigate', (event) => event.preventDefault())
  contents.setWindowOpenHandler(() => ({ action: 'deny' }))
})

void app.whenReady().then(async () => {
  guardMicrophone(session.defaultSession, { origin: ORIGIN, systemPreferences })
  connectAsNativeClient(session.defaultSession, SIGNAL)
  protocol.handle('app', async (request) => {
    const { host, pathname } = new URL(request.url)
    if (host !== 'parley') return new Response(null, { status: 404 })
    // 业务接口由主进程转发，对页面来说是同源的，不需要放宽跨域。
    if (pathname.startsWith('/api/'))
      return net.fetch(BACKEND + pathname, {
        method: request.method,
        headers: {
          Authorization: request.headers.get('Authorization') ?? '',
          'Content-Type': 'application/json',
        },
        body: await request.text(),
        signal: request.signal,
      })
    const file = resolve(PAGES, pathname === '/' ? 'index.html' : `.${pathname}`)
    const content = file.startsWith(PAGES) && (await readFile(file).catch(() => undefined))
    if (!content) return new Response(null, { status: 404 })
    return new Response(new Uint8Array(content), {
      headers: {
        'Content-Type': TYPES[extname(file)] ?? 'application/octet-stream',
        'Content-Security-Policy': POLICY,
      },
    })
  })
  const window = new BrowserWindow({
    width: 920,
    height: 620,
    show: process.env.PARLEY_DEMO_HIDDEN !== '1',
    webPreferences: { sandbox: true, contextIsolation: true, nodeIntegration: false },
  })
  // 从网页版复制来的入口，例如 PARLEY_DEMO_ENTRY='#guest=…'
  await window.loadURL(`${ORIGIN}/${process.env.PARLEY_DEMO_ENTRY ?? ''}`)
})
app.on('window-all-closed', () => app.quit())
