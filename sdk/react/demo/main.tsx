import { StrictMode, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { ticketRefresher, VoiceCall } from '../src/index.ts'
import '../src/styles.css'
import './demo.css'

// 链接里的个人口令代替真实登录。只放在 # 后面，不会发给服务器日志。
const [, role, key] = /^#(host|guest)=([\w-]+)$/.exec(location.hash) ?? []

async function post<T>(path: string, body: object = {}): Promise<T> {
  const response = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${key}` },
    body: JSON.stringify(body),
  })
  if (!response.ok) throw Error(`HTTP ${response.status}`)
  return response.json()
}

const getTicket = ticketRefresher('/api/ticket', key)

function Meeting() {
  const host = role === 'host'
  return (
    <main>
      <VoiceCall
        title="项目评审"
        selfName={host ? '主持人' : '访客'}
        peerName={host ? '访客' : '主持人'}
        getTicket={getTicket}
        onLeave={host ? undefined : () => post('/api/leave')}
        onEnd={host ? () => post('/api/end') : undefined}
      />
      {host && <HostTools />}
    </main>
  )
}

interface Guest {
  state: string
  muted: boolean
  mediaPending: boolean
}

/** 会控属于接入方的业务界面，这里只为演示服务器禁麦等效果。 */
function HostTools() {
  const [guest, setGuest] = useState<Guest>()
  const [error, setError] = useState('')
  useEffect(() => {
    const refresh = () => post<Guest>('/api/guest').then(setGuest, () => setGuest(undefined))
    void refresh()
    const timer = setInterval(refresh, 1000)
    return () => clearInterval(timer)
  }, [])
  const run = (command: string) => () => {
    setError('')
    post(`/api/control/${command}`).catch((e: Error) => setError(e.message))
  }
  return (
    <section className="host-tools" aria-label="会控">
      <p data-testid="guest-state">
        访客：{guest?.state ?? '未知'}
        {guest?.muted && '，个人禁麦'}
        {guest?.mediaPending && '，等待节点确认'}
      </p>
      <div>
        <button type="button" onClick={run('admit')}>准许入会</button>
        <button type="button" onClick={run('mute')}>个人禁麦</button>
        <button type="button" onClick={run('unmute')}>解除个人禁麦</button>
        <button type="button" onClick={run('mute-all')}>全场禁麦</button>
        <button type="button" onClick={run('unmute-all')}>解除全场禁麦</button>
        <button type="button" onClick={run('remove')}>移出</button>
      </div>
      {error && <p role="alert">操作失败：{error}</p>}
    </section>
  )
}

function Start() {
  const [links, setLinks] = useState<{ host: string; guest: string }>()
  const [error, setError] = useState('')
  return (
    <main className="start">
      <h1>Parley 双人语音</h1>
      <button
        type="button"
        onClick={() =>
          post<{ host: string; guest: string }>('/api/meetings').then(setLinks, (e: Error) =>
            setError(e.message),
          )
        }
      >
        新建会议
      </button>
      {error && <p role="alert">新建失败：{error}</p>}
      {links && (
        <>
          <p>分别在两个窗口打开，请戴耳机：</p>
          <a href={`#host=${links.host}`} target="_blank" rel="noreferrer">主持人入口</a>
          <a href={`#guest=${links.guest}`} target="_blank" rel="noreferrer">访客入口</a>
        </>
      )}
    </main>
  )
}

const root = document.getElementById('root')
if (root) createRoot(root).render(<StrictMode>{role && key ? <Meeting /> : <Start />}</StrictMode>)
