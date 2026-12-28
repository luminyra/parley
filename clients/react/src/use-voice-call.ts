import { useCallback, useEffect, useRef, useState } from 'react'
import { IDLE, type VoiceOptions, VoiceSession, type VoiceState } from './session.ts'

export interface VoiceCallControls {
  state: VoiceState
  /** 首次加入或结束后重新加入。在点击事件里调用。 */
  join(): void
  leave(): void
  setMicrophone(enabled: boolean): void
}

/** 换会议或换身份时请给组件换 key，不要只换回调。 */
export function useVoiceCall(options: VoiceOptions): VoiceCallControls {
  const [state, setState] = useState<VoiceState>(IDLE)
  const session = useRef<VoiceSession | null>(null)
  const latest = useRef(options)
  useEffect(() => {
    latest.current = options
  })

  useEffect(() => {
    // 刷新页面不算离会，业务席位留给重连。
    const close = () => session.current?.close()
    window.addEventListener('pagehide', close)
    return () => {
      window.removeEventListener('pagehide', close)
      const last = session.current
      session.current = null
      last?.close()
    }
  }, [])

  const active = useRef(false)
  const join = useCallback(() => {
    if (session.current && active.current) return
    const next = new VoiceSession(
      {
        ice: latest.current.ice,
        getTicket: (request) => latest.current.getTicket(request),
        onLeave: async () => latest.current.onLeave?.(),
      },
      (value) => {
        if (session.current !== next) return
        active.current = value.phase !== 'ended'
        setState(value)
      },
    )
    session.current = next
    active.current = true
    next.start()
  }, [])
  const leave = useCallback(() => void session.current?.leave(), [])
  const setMicrophone = useCallback(
    (enabled: boolean) => void session.current?.setMicrophone(enabled),
    [],
  )
  return { state, join, leave, setMicrophone }
}
