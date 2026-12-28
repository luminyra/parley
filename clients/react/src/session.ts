import {
  joinVoice,
  PROTOCOL,
  type TicketResponse,
  type TicketSource,
  type VoiceConnection,
  type VoiceSignal,
} from './voice.ts'

export type EndReason =
  /** 本人离开。 */
  | 'left'
  /** 业务后端不准入会，还没连上过。 */
  | 'denied'
  | 'removed'
  | 'ended'
  | 'replaced'
  | 'unauthorized'
  /** 重连预算用完，或节点没给原因就断开。 */
  | 'disconnected'
  /** 没能领到可用的票。 */
  | 'failed'

export type MicrophoneIssue = 'denied' | 'missing' | 'unavailable' | 'lost'

export interface VoiceState {
  phase: 'idle' | 'connecting' | 'waiting' | 'connected' | 'reconnecting' | 'ended'
  reason?: EndReason
  /** 本人的麦克风正在采集并发送。 */
  microphone: boolean
  /** 服务器是否允许发言；个人和全场禁麦在协议里不区分。 */
  allowed: boolean
  /** 刚被解除禁麦，还没有自己开麦。 */
  lifted: boolean
  /** 正在等系统或浏览器给麦克风。 */
  opening: boolean
  issue?: MicrophoneIssue
  /** 最近一次采样收到了对方的音频包。协议不告知对方是否在场或静音。 */
  receiving: boolean
  remote?: MediaStream
  /** 离开时没能通知业务后端归还席位。 */
  leaveFailed?: boolean
}

export interface VoiceOptions {
  /** 首次入会、等候和每次重连都调它。票只能用一次，不要缓存。 */
  getTicket: TicketSource
  ice?: RTCConfiguration
  /** 本人点「离开」后归还业务席位。被移出、结束、替换和关页面时不调。 */
  onLeave?: () => Promise<unknown>
}

export const IDLE: VoiceState = {
  phase: 'idle',
  microphone: false,
  allowed: true,
  lifted: false,
  opening: false,
  receiving: false,
}

const REQUEST_TIMEOUT = 10_000
const WAITING_INTERVAL = 5_000
const SYNCING_INTERVAL = 1_000
const MAX_FAILURES = 5
const STATS_INTERVAL = 2_000
const LOOPBACK = ['localhost', '127.0.0.1', '[::1]']
const TERMINAL = new Set<unknown>(['removed', 'ended', 'replaced', 'unauthorized'])

/** 凭证只能走 WSS；明文只留给本机联调。 */
export function assertTicket(ticket: TicketResponse): TicketResponse {
  if ('state' in ticket) {
    if (ticket.state === 'waiting' || ticket.state === 'syncing') return ticket
    throw Error('Unknown admission state')
  }
  const url = URL.canParse(ticket.url) ? new URL(ticket.url) : null
  if (
    ticket.protocol !== PROTOCOL ||
    !ticket.token ||
    !url ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    !(url.protocol === 'wss:' || (url.protocol === 'ws:' && LOOPBACK.includes(url.hostname)))
  )
    throw Error('Invalid native ticket')
  return ticket
}

function microphoneIssue(error: unknown): MicrophoneIssue {
  switch (error instanceof Error ? error.name : '') {
    case 'NotAllowedError':
    case 'SecurityError':
      return 'denied'
    case 'NotFoundError':
      return 'missing'
    default:
      return 'unavailable'
  }
}

/**
 * 一次入会。结束后不能复用，重新加入要新建。
 *
 * voice.js 全程只认一条音轨，所以交给它的是 Web Audio 的输出，真正的麦克风在本人开麦时
 * 才接上、静音时立刻释放。这样不授权也能旁听，拔掉麦克风也不用断开通话。
 */
export class VoiceSession {
  #state: VoiceState = { ...IDLE, phase: 'connecting' }
  #call?: VoiceConnection
  #context?: AudioContext
  #output?: MediaStreamAudioDestinationNode
  #input?: { stream: MediaStream; source: MediaStreamAudioSourceNode }
  /** 每次静音、禁麦、断开都加一，作废还没返回的麦克风请求。 */
  #request = 0
  #packets = 0
  #joined = false
  #stats?: ReturnType<typeof setInterval>
  readonly #abort = new AbortController()
  readonly #options: VoiceOptions
  readonly #update: (state: VoiceState) => void

  constructor(options: VoiceOptions, update: (state: VoiceState) => void) {
    this.#options = options
    this.#update = update
  }

  get #closed() {
    return this.#abort.signal.aborted
  }

  #set(patch: Partial<VoiceState>) {
    if (this.#state.phase === 'ended' && !('leaveFailed' in patch)) return
    this.#state = { ...this.#state, ...patch }
    this.#update(this.#state)
  }

  /** 要在用户手势里调用，不然浏览器会把声音挂起。 */
  start() {
    this.#set({})
    void this.#run().catch(() => this.#end('failed'))
  }

  async #run() {
    this.#context = new AudioContext()
    this.#output = this.#context.createMediaStreamDestination()
    while (!this.#closed) {
      const ticket = await this.#admission()
      if (this.#closed) return
      const signal = await this.#connect(ticket)
      if (signal !== 'waiting') return this.#end(signal === 'closed' ? 'disconnected' : signal)
      // 席位被收回，要重新等人放行。
      this.#mute()
      this.#set({ phase: 'waiting', remote: undefined, receiving: false })
      await this.#sleep(WAITING_INTERVAL)
    }
  }

  readonly #ticket: TicketSource = async ({ signal }) => {
    const limit = AbortSignal.any([
      signal,
      this.#abort.signal,
      AbortSignal.timeout(REQUEST_TIMEOUT),
    ])
    // 接入方可能没用 signal，不能让它把流程挂住。
    const aborted = new Promise<never>((_, reject) => {
      limit.addEventListener('abort', () => reject(limit.reason), { once: true })
    })
    return assertTicket(await Promise.race([this.#options.getTicket({ signal: limit }), aborted]))
  }

  async #admission() {
    let failures = 0
    for (;;) {
      let delay = WAITING_INTERVAL
      try {
        const ticket = await this.#ticket({ signal: this.#abort.signal })
        if (!('state' in ticket)) return ticket
        failures = 0
        if (ticket.state === 'waiting') this.#set({ phase: 'waiting' })
        else delay = SYNCING_INTERVAL
      } catch (error) {
        const reason = (error as { reason?: unknown } | null)?.reason
        if (TERMINAL.has(reason))
          this.#end(reason === 'removed' && !this.#joined ? 'denied' : (reason as EndReason))
        // 还没进等候时直接报错让人重试；已经在等候就容忍短暂的网络问题。
        else if (this.#state.phase !== 'waiting' || ++failures >= MAX_FAILURES) this.#end('failed')
      }
      if (this.#closed) throw Error('closed')
      await this.#sleep(delay)
      if (this.#closed) throw Error('closed')
    }
  }

  #connect(ticket: { url: string; token: string }) {
    type Final = Exclude<VoiceSignal, 'connected' | 'reconnecting'>
    const stream = this.#output?.stream
    if (!stream) throw Error('No audio output')
    if (this.#state.phase !== 'connecting') this.#set({ phase: 'connecting' })
    return new Promise<Final>((resolve) => {
      joinVoice({
        url: ticket.url,
        token: ticket.token,
        stream,
        ice: this.#options.ice,
        signal: this.#abort.signal,
        refreshTicket: this.#ticket,
        onTrack: (remote) => this.#set({ remote }),
        onPermission: (allowed) => this.#permission(allowed),
        onState: (signal) => {
          if (signal === 'connected') {
            this.#packets = 0
            this.#joined = true
            this.#set({ phase: 'connected' })
          } else if (signal === 'reconnecting') {
            this.#set({ phase: 'reconnecting', receiving: false })
          } else {
            this.#call = undefined
            clearInterval(this.#stats)
            resolve(signal)
          }
        },
      }).then(
        (call) => {
          if (this.#closed) return call.close()
          this.#call = call
          // 音轨默认是开的；没接麦克风时也关掉，等本人操作。
          call.setMicrophone(false)
          clearInterval(this.#stats)
          this.#stats = setInterval(() => void this.#sample(), STATS_INTERVAL)
          void this.#sample()
        },
        () => {}, // 原因已经由 onState 给出。
      )
    })
  }

  #permission(allowed: boolean) {
    if (!allowed) this.#mute()
    this.#set({
      allowed,
      lifted: allowed && (this.#state.lifted || !this.#state.allowed),
    })
  }

  async #sample() {
    const pc = this.#call?.pc
    if (!pc || this.#state.phase !== 'connected') return
    let packets = 0
    try {
      for (const item of (await pc.getStats()).values())
        if (item.type === 'inbound-rtp' && item.kind === 'audio') packets = item.packetsReceived
    } catch {
      return
    }
    if (this.#state.phase !== 'connected' || pc !== this.#call?.pc) return
    const receiving = packets > this.#packets
    this.#packets = packets
    if (receiving !== this.#state.receiving) this.#set({ receiving })
  }

  async setMicrophone(enabled: boolean): Promise<void> {
    if (!enabled) return this.#mute()
    const { phase, allowed, opening, microphone } = this.#state
    if (phase !== 'connected' || !allowed || opening || microphone) return
    const request = ++this.#request
    this.#set({ opening: true, issue: undefined })
    // 手势里恢复；自动入会时它可能还挂着。
    void this.#context?.resume().catch(() => {})
    let stream: MediaStream
    try {
      stream = await navigator.mediaDevices.getUserMedia({
        audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true },
      })
    } catch (error) {
      if (request === this.#request) this.#set({ opening: false, issue: microphoneIssue(error) })
      return
    }
    const track = stream.getAudioTracks()[0]
    // 弹窗期间可能已被禁麦、断开或离开；要由本人重新点。
    if (
      request !== this.#request ||
      !track ||
      !this.#context ||
      !this.#output ||
      !this.#call?.setMicrophone(true)
    ) {
      for (const t of stream.getTracks()) t.stop()
      if (request === this.#request) this.#set({ opening: false })
      return
    }
    let source: MediaStreamAudioSourceNode
    try {
      source = this.#context.createMediaStreamSource(stream)
      source.connect(this.#output)
    } catch {
      // Firefox 不接受采样率和 AudioContext 不同的麦克风。
      for (const t of stream.getTracks()) t.stop()
      this.#mute()
      return this.#set({ issue: 'unavailable' })
    }
    this.#input = { stream, source }
    track.addEventListener('ended', () => {
      if (this.#input?.stream !== stream) return
      this.#mute()
      this.#set({ issue: 'lost' })
    })
    this.#set({ opening: false, microphone: true, lifted: false })
  }

  /** 关闭发送并立刻释放设备，系统的录音指示随之熄灭。 */
  #mute() {
    this.#request++
    this.#call?.setMicrophone(false)
    const input = this.#input
    this.#input = undefined
    input?.source.disconnect()
    for (const track of input?.stream.getTracks() ?? []) track.stop()
    if (this.#state.microphone || this.#state.opening)
      this.#set({ microphone: false, opening: false })
  }

  #end(reason: EndReason) {
    if (this.#closed) return
    this.#mute()
    this.#set({ phase: 'ended', reason, remote: undefined, receiving: false, lifted: false })
    clearInterval(this.#stats)
    this.#abort.abort()
    this.#call?.close()
    void this.#context?.close().catch(() => {})
  }

  /** 只断开媒体，业务席位保留（刷新页面、组件卸载）。 */
  close() {
    this.#end('left')
  }

  /** 本人离开：断开媒体，再归还业务席位。 */
  async leave(): Promise<void> {
    if (this.#closed) return
    this.#end('left')
    try {
      await this.#options.onLeave?.()
    } catch {
      this.#set({ leaveFailed: true })
    }
  }

  #sleep(ms: number) {
    return new Promise<void>((resolve) => {
      const done = () => {
        clearTimeout(timer)
        this.#abort.signal.removeEventListener('abort', done)
        resolve()
      }
      const timer = setTimeout(done, ms)
      this.#abort.signal.addEventListener('abort', done)
    })
  }
}
