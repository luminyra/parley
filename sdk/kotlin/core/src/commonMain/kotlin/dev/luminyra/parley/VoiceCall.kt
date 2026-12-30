package dev.luminyra.parley

import kotlin.math.min
import kotlin.random.Random
import kotlin.time.ComparableTimeMark
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.seconds
import kotlin.time.TimeSource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.cancelChildren
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.flow.updateAndGet
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull

enum class Phase { Joining, Waiting, Connecting, Connected, Reconnecting, Finished }

/** 通话结束的原因，都是终态，不会自动再连。 */
enum class End { Closed, Removed, Ended, Replaced, Waiting, Unauthorized, Disconnected }

data class CallState(
    val phase: Phase = Phase.Joining,
    val end: End? = null,
    /** 服务器是否允许发言，个人或全场禁麦任一生效都是 false。 */
    val allowed: Boolean = true,
    /** 本人是否开麦。被禁麦时变 false，解禁后不会自己变回来。 */
    val microphone: Boolean = false,
    /** 录音设备打不开，再开一次麦会换一条新连接重试。 */
    val microphoneFailed: Boolean = false,
    val hearing: Boolean = false,
)

/** 一场通话，行为和网页端的 `internal/rtc/voice.js` 一致。[run] 只能调一次，取消它就是主动离开。 */
class VoiceCall(
    private val tickets: TicketSource,
    private val peers: PeerFactory,
    private val signals: Signals,
    microphone: Boolean,
    private val clock: TimeSource.WithComparableMarks = TimeSource.Monotonic,
    private val random: Random = Random.Default,
) {
    private val mutable = MutableStateFlow(CallState(microphone = microphone))
    val state: StateFlow<CallState> = mutable.asStateFlow()

    /** 本人开关麦。返回实际结果：禁麦或已结束时打不开。 */
    fun setMicrophone(on: Boolean): Boolean = mutable.updateAndGet {
        val open = on && it.allowed && it.phase != Phase.Finished
        it.copy(microphone = open, microphoneFailed = it.microphoneFailed && !open)
    }.microphone

    suspend fun run(): End {
        var end = End.Closed
        try {
            end = keepConnected()
            return end
        } finally {
            mutable.update { it.copy(phase = Phase.Finished, end = end, microphone = false, hearing = false) }
        }
    }

    private suspend fun keepConnected(): End {
        var joined = false
        var tries = 0
        var outage: ComparableTimeMark? = null
        while (true) {
            when (val answer = withTimeoutOrNull(6.seconds) { fetch() }) {
                is TicketAnswer.Denied -> return answer.end
                TicketAnswer.Waiting -> {
                    // 入会前在等候室里等；通话中席位被收回则结束，由本人决定是否重新等候。
                    if (joined) return End.Waiting
                    mutable.update { it.copy(phase = Phase.Waiting) }
                    tries = 0
                    outage = null
                    delay(5.seconds)
                    continue
                }
                is TicketAnswer.Ready -> {
                    mutable.update { it.copy(phase = if (joined) Phase.Reconnecting else Phase.Connecting) }
                    val result = attempt(answer.ticket)
                    result.end?.let { return it }
                    val stable = result.connected?.let { it.elapsedNow() >= 10.seconds } ?: false
                    joined = joined || result.connected != null
                    // 稳定连过才重新计数，反复闪断也有上限。
                    if (stable) {
                        tries = 0
                        outage = null
                    }
                }
                TicketAnswer.Syncing, null -> Unit
            }
            val since = outage ?: clock.markNow().also { outage = it }
            if (tries >= 6 || since.elapsedNow() > 90.seconds) return End.Disconnected
            if (joined) mutable.update { it.copy(phase = Phase.Reconnecting) }
            delay(min(5000, 300 shl tries).milliseconds * (0.8 + random.nextDouble() * 0.4))
            tries++
        }
    }

    private suspend fun fetch(): TicketAnswer? = try {
        tickets.fetch()
    } catch (e: CancellationException) {
        throw e
    } catch (_: Exception) {
        null
    }

    /** [end] 为空是网络原因，可以换票再连。 */
    private class Result(val end: End?, val connected: ComparableTimeMark?)

    private sealed interface Input {
        class Signal(val text: String) : Input
        class Media(val event: PeerEvent) : Input
        data object Microphone : Input
        data object Lost : Input
    }

    /** 一张票、一条信令、一条媒体连接。所有事件排成一队处理，终止通知先到先算。 */
    private suspend fun attempt(ticket: Ticket): Result {
        val peer = peers.create()
        var connected: ComparableTimeMark? = null
        try {
            val end = coroutineScope {
                val inputs = Channel<Input>(Channel.UNLIMITED)
                launch { for (event in peer.events) inputs.trySend(Input.Media(event)) }
                launch { negotiate(peer, ticket, inputs) }
                launch {
                    state.map { it.microphone }.distinctUntilChanged().collect { inputs.trySend(Input.Microphone) }
                }
                try {
                    handle(peer, inputs) { connected = connected ?: clock.markNow() }
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Exception) {
                    null
                } finally {
                    coroutineContext.cancelChildren()
                }
            }
            return Result(end, connected)
        } finally {
            withContext(NonCancellable) { peer.close() }
            mutable.update { it.copy(hearing = false) }
        }
    }

    private suspend fun negotiate(peer: VoicePeer, ticket: Ticket, inputs: Channel<Input>) {
        try {
            val offer = json.encodeToString(SignalMessage("offer", token = ticket.token, sdp = peer.offer()))
            signals.open(ticket.url) {
                send(offer)
                while (true) inputs.trySend(Input.Signal(receive() ?: break))
            }
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            // 下面统一按断线处理。
        } finally {
            inputs.trySend(Input.Lost)
        }
    }

    private suspend fun CoroutineScope.handle(peer: VoicePeer, inputs: Channel<Input>, onConnected: () -> Unit): End? {
        fun loseAfter(seconds: Int) = launch {
            delay(seconds.seconds)
            inputs.trySend(Input.Lost)
        }
        var timer: Job = loseAfter(20)
        var live = false
        var capturing = false
        var broken = false
        for (input in inputs) {
            when (input) {
                Input.Lost -> return null
                Input.Microphone -> Unit
                is Input.Signal -> {
                    val message = json.decodeFromString<SignalMessage>(input.text)
                    when (message.type) {
                        "leave" -> return when (message.reason) {
                            "removed" -> End.Removed
                            "ended" -> End.Ended
                            "replaced" -> End.Replaced
                            else -> End.Closed
                        }
                        "answer", "permissions" -> Unit
                        else -> return null
                    }
                    message.microphone?.let { allowed ->
                        mutable.update { it.copy(allowed = allowed, microphone = it.microphone && allowed) }
                    }
                    if (message.type == "answer") peer.accept(message.sdp ?: return null)
                }
                is Input.Media -> when (input.event) {
                    PeerEvent.Failed -> return null
                    PeerEvent.Disconnected -> {
                        timer.cancel()
                        timer = loseAfter(3)
                    }
                    PeerEvent.Connected -> {
                        timer.cancel()
                        if (!live) {
                            live = true
                            onConnected()
                            mutable.update { it.copy(phase = Phase.Connected) }
                            launch { listen(peer) }
                        }
                    }
                    PeerEvent.MicrophoneFailed -> {
                        broken = true
                        mutable.update { it.copy(microphone = false, microphoneFailed = true) }
                    }
                }
            }
            // 连上、且服务器允许以后才采集。
            val want = live && state.value.microphone
            if (want && broken) return null
            if (want != capturing) {
                peer.microphone(want)
                capturing = want
            }
        }
        return null
    }

    private suspend fun listen(peer: VoicePeer) {
        while (true) {
            delay(500.milliseconds)
            val hearing = try {
                peer.hearing()
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                false
            }
            mutable.update { it.copy(hearing = hearing) }
        }
    }
}
