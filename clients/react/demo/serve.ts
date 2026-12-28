// 一次性本机演示栈：PostgreSQL 容器、parley、parley-rtc，加上扮演业务后端的这个进程。
// 退出时全部清掉。应用密钥只在本进程内。
import { type ChildProcess, execFile, spawn } from 'node:child_process'
import { randomBytes, randomUUID } from 'node:crypto'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http'
import { type AddressInfo, connect, createServer as createSocket } from 'node:net'
import { tmpdir } from 'node:os'
import { extname, join, resolve } from 'node:path'
import { promisify } from 'node:util'

const run = promisify(execFile)
const PORT = Number(process.env.PORT ?? 7890)
const ORIGIN = `http://127.0.0.1:${PORT}`
const PARLEY = process.env.PARLEY_ROOT ?? resolve(import.meta.dirname, '../../..')
const PAGES = resolve(import.meta.dirname, '../demo-dist')

const work = await mkdtemp(join(tmpdir(), 'parley-react-'))
const children: ChildProcess[] = []
let database = ''
let stopping = false
async function stop(code: number) {
  if (stopping) return
  stopping = true
  for (const child of children) child.kill()
  if (database) await run('docker', ['rm', '-fv', database]).catch(console.error)
  await rm(work, { recursive: true, force: true })
  process.exit(code)
}
process.on('SIGINT', () => void stop(0))
process.on('SIGTERM', () => void stop(0))

const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms))

function freePort(): Promise<number> {
  return new Promise((done, fail) => {
    const socket = createSocket()
    socket.once('error', fail)
    socket.listen(0, '127.0.0.1', () => {
      const { port } = socket.address() as AddressInfo
      socket.close(() => done(port))
    })
  })
}

async function until(what: string, check: () => Promise<unknown>) {
  for (let i = 0; i < 100; i++) {
    if (await check().then(() => true, () => false)) return
    await sleep(200)
  }
  throw Error(`${what} 没有启动`)
}

const reachable = (port: number) =>
  new Promise<void>((done, fail) => {
    const socket = connect(port, '127.0.0.1', () => {
      socket.destroy()
      done()
    })
    socket.once('error', fail)
  })

interface Person {
  role: 'host' | 'guest'
  session: string
  guest: string
  credential: string
}
const people = new Map<string, Person>()

async function main() {
  const go = { cwd: PARLEY, env: { ...process.env, GOWORK: 'off', CGO_ENABLED: '0' } }
  await Promise.all([
    run('go', ['build', '-tags', 'parley_native', '-o', `${work}/parley`, './cmd/parley'], go),
    run('go', ['build', '-o', `${work}/parley-rtc`, './cmd/parley-rtc'], go),
  ])
  const password = randomBytes(24).toString('hex')
  database = (
    await run(
      'docker',
      ['run', '--rm', '-d', '-p', '127.0.0.1::5432', '-e', 'POSTGRES_PASSWORD', 'postgres:18-alpine'],
      { env: { ...process.env, POSTGRES_PASSWORD: password } },
    )
  ).stdout.trim()
  const address = (await run('docker', ['port', database, '5432/tcp'])).stdout.trim()
  await until('PostgreSQL', () =>
    run('docker', ['exec', database, 'pg_isready', '-q', '-h', '127.0.0.1']),
  )

  const [api, rtc, admin] = await Promise.all([freePort(), freePort(), freePort()])
  const env = {
    ...process.env,
    PARLEY_MEDIA: 'native',
    PARLEY_DATABASE_URL: `postgres://postgres:${password}@${address}/postgres?sslmode=disable`,
    PARLEY_RTC_KEY: randomBytes(32).toString('hex'),
    PARLEY_LISTEN: `127.0.0.1:${api}`,
    PARLEY_RTC_LISTEN: `127.0.0.1:${rtc}`,
    PARLEY_RTC_ADMIN_LISTEN: `127.0.0.1:${admin}`,
    PARLEY_RTC_ADMIN_URL: `http://127.0.0.1:${admin}`,
    // 信令和页面同源，由下面的 upgrade 转给节点。
    PARLEY_RTC_PUBLIC_URL: `ws://127.0.0.1:${PORT}/rtc/v1`,
  }
  await run(`${work}/parley`, ['migrate'], { env })
  const appKey = (await run(`${work}/parley`, ['app-create', 'react-demo'], { env })).stdout.trim()
  for (const [bin, ...args] of [['parley-rtc'], ['parley', 'serve']] as const) {
    const child = spawn(`${work}/${bin}`, args, { env, stdio: ['ignore', 'inherit', 'inherit'] })
    child.once('exit', () => {
      if (stopping) return
      console.error(`${bin} 意外退出`)
      void stop(1)
    })
    children.push(child)
  }
  await Promise.all([
    until('parley-rtc', () => reachable(rtc)),
    until('parley', () => reachable(api)),
  ])

  const parley = (path: string, key: string, body?: object, method = 'POST') =>
    fetch(`http://127.0.0.1:${api}${path}`, {
      method,
      headers: { Authorization: `Bearer ${key}` },
      body: body && JSON.stringify(body),
    })
  const must = async (response: Promise<Response>) => {
    const r = await response
    if (!r.ok) throw Error(`Parley ${r.status}`)
    return r.json()
  }

  async function createMeeting() {
    const meeting = { requestId: randomUUID(), ownerId: 'host', title: '项目评审', capacity: 2 }
    const { sessionId } = await must(parley('/v1/backend/meetings', appKey, meeting))
    const base = `/v1/backend/sessions/${sessionId}`
    const { invitation } = await must(parley(`${base}/invitations`, appKey))
    const guest = await must(parley('/v1/guest/redeem', invitation, { displayName: '访客' }))
    const add = (role: Person['role']) => {
      const key = randomBytes(24).toString('base64url')
      people.set(key, {
        role,
        session: sessionId,
        guest: guest.guestId,
        credential: guest.credential,
      })
      return key
    }
    return { host: add('host'), guest: add('guest') }
  }

  /** 只有这里知道应用密钥。主持人的动作先核对角色，状态码原样转发给前端。 */
  async function backend(path: string, person: Person): Promise<Response> {
    const base = `/v1/backend/sessions/${person.session}`
    if (path === '/api/ticket')
      return person.role === 'host'
        ? parley(`${base}/host-ticket`, appKey)
        : parley('/v1/guest/ticket', person.credential)
    if (path === '/api/leave' && person.role === 'guest')
      return parley('/v1/guest/leave', person.credential)
    if (person.role !== 'host') return Response.json({}, { status: 403 })
    if (path === '/api/end') return parley(`${base}/end`, appKey)
    if (path === '/api/guest') {
      const list = await must(parley(`${base}/guests`, appKey, undefined, 'GET'))
      return Response.json(list.guests[0])
    }
    const command = path.replace('/api/control/', '')
    if (['mute-all', 'unmute-all'].includes(command))
      return parley(`${base}/microphone-policy`, appKey, { muted: command === 'mute-all' })
    if (['admit', 'mute', 'unmute', 'remove'].includes(command))
      return parley(`${base}/guests/${person.guest}/${command}`, appKey)
    return Response.json({}, { status: 404 })
  }

  const TYPES: Record<string, string> = {
    '.html': 'text/html; charset=utf-8',
    '.js': 'text/javascript',
    '.css': 'text/css',
  }
  async function handle(req: IncomingMessage, res: ServerResponse) {
    const { pathname } = new URL(req.url ?? '/', ORIGIN)
    if (req.method === 'POST') {
      const send = (status: number, body: string) =>
        res
          .writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' })
          .end(body)
      if (pathname === '/api/meetings') return send(200, JSON.stringify(await createMeeting()))
      const person = people.get(req.headers.authorization?.replace(/^Bearer /, '') ?? '')
      if (!person) return send(401, '{}')
      const response = await backend(pathname, person)
      return send(response.status, await response.text())
    }
    const file = resolve(PAGES, pathname === '/' ? 'index.html' : `.${pathname}`)
    const content = file.startsWith(PAGES) && (await readFile(file).catch(() => undefined))
    if (!content) return res.writeHead(404).end()
    res.writeHead(200, {
      'Content-Type': TYPES[extname(file)] ?? 'application/octet-stream',
      'Referrer-Policy': 'no-referrer',
    })
    res.end(content)
  }

  const server = createServer((req, res) => {
    handle(req, res).catch((error: Error) => {
      console.error(error.message)
      if (!res.headersSent) res.writeHead(502)
      res.end('{}')
    })
  })
  server.on('upgrade', (req, socket, head) => {
    if (req.url !== '/rtc/v1') return socket.destroy()
    const node = connect(rtc, '127.0.0.1', () => {
      const lines = [`GET ${req.url} HTTP/1.1`]
      for (let i = 0; i < req.rawHeaders.length; i += 2)
        lines.push(`${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}`)
      node.write(`${lines.join('\r\n')}\r\n\r\n`)
      node.write(head)
      node.pipe(socket).pipe(node)
    })
    node.on('error', () => socket.destroy())
    socket.on('error', () => node.destroy())
  })
  await new Promise<void>((done, fail) => {
    server.once('error', fail)
    server.listen(PORT, '127.0.0.1', done)
  })
  console.log(`演示：${ORIGIN}`)
}

main().catch(async (error: Error) => {
  console.error(error)
  await stop(1)
})
