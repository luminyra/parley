import { type LucideIcon, Mic, MicOff, Phone, PhoneOff, UserRound, Volume2 } from 'lucide-react'
import { type ReactNode, useEffect, useRef, useState } from 'react'
import type { MicrophoneIssue, VoiceOptions, VoiceState } from './session.ts'
import { type Locale, STRINGS, type Strings } from './strings.ts'
import { useVoiceCall } from './use-voice-call.ts'

export interface VoiceCallProps extends VoiceOptions {
  title?: string
  selfName?: string
  peerName?: string
  locale?: Locale
  /** 覆盖个别文案。 */
  strings?: Partial<Strings>
  /** 只给主持人传：由业务后端结束整场会议。传了才显示「结束会议」。 */
  onEnd?: () => Promise<unknown>
  /** 状态变化，供外层记录或关闭弹框。 */
  onStateChange?: (state: VoiceState) => void
}

export function VoiceCall(props: VoiceCallProps) {
  const { title, selfName, peerName, locale = 'zh', strings, onEnd, onStateChange } = props
  const t: Strings = { ...STRINGS[locale], ...strings }
  const { state, join, leave, setMicrophone } = useVoiceCall(props)
  const { phase, microphone } = state
  const live = phase === 'connected' || phase === 'reconnecting'
  const joinable = phase === 'idle' || (phase === 'ended' && canRejoin(state))

  const notify = useRef(onStateChange)
  useEffect(() => {
    notify.current = onStateChange
  })
  useEffect(() => notify.current?.(state), [state])

  return (
    <section
      className="parley-call"
      aria-label={title ?? t.title}
      data-testid="parley-call"
      data-phase={phase}
    >
      <header>
        <h2>{title ?? t.title}</h2>
        <p role="status" data-testid="parley-status">
          {statusText(state, t)}
        </p>
      </header>
      <div className="parley-people">
        <Person
          name={peerName ?? t.peer}
          note={phase === 'connected' && !state.receiving ? t.noAudio : undefined}
          testid="parley-peer"
        />
        <Person name={selfName ?? t.you} muted={live && !microphone} testid="parley-self" />
      </div>
      <p className="parley-notice" role="alert" data-testid="parley-notice">
        {live && noticeText(state, t)}
      </p>
      <div className="parley-actions">
        {live && (
          <>
            <Playback stream={state.remote} label={t.speaker} />
            <Button
              icon={microphone ? Mic : MicOff}
              label={state.opening ? t.opening : microphone ? t.mute : t.unmute}
              busy={state.opening}
              // 重连时仍能静音，但开麦要等连上。
              disabled={!microphone && (phase !== 'connected' || !state.allowed)}
              onPress={() => setMicrophone(!microphone)}
            />
          </>
        )}
        {joinable ? (
          <Button
            kind="dark"
            icon={Phone}
            label={phase === 'idle' ? t.join : t.rejoin}
            onPress={join}
          />
        ) : (
          phase !== 'ended' && (
            <Button kind="dark" icon={PhoneOff} label={t.leave} onPress={leave} />
          )
        )}
        {live && onEnd && <EndMeeting end={onEnd} t={t} />}
      </div>
    </section>
  )
}

/** 移出、结束、身份失效由业务后端决定，重试没有意义。 */
function canRejoin({ reason }: VoiceState) {
  return !['denied', 'removed', 'ended', 'unauthorized'].includes(reason ?? '')
}

function statusText(state: VoiceState, t: Strings): string {
  switch (state.phase) {
    case 'idle':
      return t.ready
    case 'ended':
      return state.leaveFailed ? t.leaveFailed : t[state.reason ?? 'disconnected']
    default:
      return t[state.phase]
  }
}

function noticeText({ allowed, issue, lifted }: VoiceState, t: Strings): string | undefined {
  if (!allowed) return t.banned
  const issues: Record<MicrophoneIssue, string> = {
    denied: t.micDenied,
    missing: t.micMissing,
    unavailable: t.micUnavailable,
    lost: t.micLost,
  }
  if (issue) return issues[issue]
  return lifted ? t.lifted : undefined
}

function Person(props: { name: string; muted?: boolean; note?: string; testid: string }) {
  return (
    <div className="parley-person" data-testid={props.testid}>
      <UserRound size={36} aria-hidden />
      <span className="parley-name">
        {props.muted && <MicOff size={14} aria-hidden data-testid="parley-muted" />}
        <span>{props.name}</span>
        {props.note && <span className="parley-note">{props.note}</span>}
      </span>
    </div>
  )
}

/** 播放对方的声音。浏览器拦下自动播放时，给一个按钮。 */
function Playback({ stream, label }: { stream?: MediaStream; label: string }) {
  const audio = useRef<HTMLAudioElement>(null)
  const [blocked, setBlocked] = useState(false)
  const play = () =>
    audio.current?.play().then(
      () => setBlocked(false),
      (error: unknown) => {
        // 换流时旧的 play() 会以 AbortError 结束，不是被拦。
        if (error instanceof Error && error.name === 'NotAllowedError') setBlocked(true)
      },
    )
  useEffect(() => {
    const element = audio.current
    if (!element) return
    element.srcObject = stream ?? null
    if (stream) void play()
    return () => {
      element.srcObject = null
    }
  }, [stream])
  return (
    <>
      <audio ref={audio} autoPlay data-testid="parley-audio" />
      {blocked && <Button icon={Volume2} label={label} onPress={() => void play()} />}
    </>
  )
}

function EndMeeting({ end, t }: { end: () => Promise<unknown>; t: Strings }) {
  const [step, setStep] = useState<'idle' | 'asking' | 'ending'>('idle')
  const [failed, setFailed] = useState(false)
  if (step === 'idle')
    return <Button kind="outline" label={t.end} onPress={() => setStep('asking')} />
  return (
    <div className="parley-confirm" role="group" aria-label={t.end}>
      <span role={failed ? 'alert' : undefined}>{failed ? t.endFailed : t.endConfirm}</span>
      <Button
        label={t.cancel}
        disabled={step === 'ending'}
        onPress={() => {
          setStep('idle')
          setFailed(false)
        }}
      />
      <Button
        kind="danger"
        label={t.end}
        busy={step === 'ending'}
        onPress={() => {
          setStep('ending')
          // 成功后等节点的结束通知，各端由同一个信号收尾。
          end().then(
            () => setFailed(false),
            () => {
              setFailed(true)
              setStep('asking')
            },
          )
        }}
      />
    </div>
  )
}

function Button(props: {
  label: ReactNode
  onPress: () => void
  icon?: LucideIcon
  kind?: 'soft' | 'dark' | 'outline' | 'danger'
  disabled?: boolean
  busy?: boolean
}) {
  const { label, onPress, icon: Icon, kind = 'soft', disabled, busy } = props
  return (
    <button
      type="button"
      className={`parley-button parley-${kind}`}
      disabled={disabled || busy}
      aria-busy={busy || undefined}
      onClick={onPress}
    >
      {Icon && <Icon size={15} aria-hidden />}
      <span>{label}</span>
    </button>
  )
}
