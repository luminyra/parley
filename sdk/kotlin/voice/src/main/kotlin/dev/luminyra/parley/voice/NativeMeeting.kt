package dev.luminyra.parley.voice

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.media.projection.MediaProjection
import android.os.SystemClock
import dev.luminyra.parley.End
import dev.luminyra.parley.MeetingTicket
import dev.luminyra.parley.MeetingTicketDenied
import dev.luminyra.parley.SignalLink
import dev.luminyra.parley.Signals
import java.util.UUID
import kotlin.random.Random
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.selects.select
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import org.webrtc.EglBase
import org.webrtc.PeerConnection
import org.webrtc.ScreenCapturerAndroid
import org.webrtc.VideoSink

enum class MeetingVideoLayer(val wire: String) { Low("low"), High("high") }
data class MeetingTrack @JvmOverloads constructor(val id: String, val source: MeetingSource, val layers: List<MeetingVideoLayer> = emptyList())
data class MeetingParticipant(val identity: String, val name: String, val sid: String, val tracks: List<MeetingTrack>)
/** [speaking] 是正在说话的人的 sid，含自己，仅在有人收集 [NativeMeeting.state] 时测量。停顿约 0.7 秒才算说完；关麦、断线和离会立即移除。 */
data class NativeMeetingState(
    val identity: String? = null,
    val sid: String? = null,
    val participants: List<MeetingParticipant> = emptyList(),
    val publishing: Set<MeetingSource> = emptySet(),
    val receiving: Set<String> = emptySet(),
    val end: End? = null,
    val mediaError: String? = null,
    val receivingLayers: Map<String, MeetingVideoLayer> = emptyMap(),
    val speaking: Set<String> = emptySet(),
)

/** 每次 [run] 重新领票。取消运行协程即离开并释放设备，重入不会自动恢复采集。 */
class NativeMeeting(
    context: Context,
    private val tickets: suspend () -> MeetingTicket,
    private val signals: Signals,
    private val ice: List<PeerConnection.IceServer> = emptyList(),
    private val sharedEgl: EglBase.Context? = null,
    autoSubscribe: Boolean = true,
) {
    private val app = context.applicationContext
    private val lane = Dispatchers.IO.limitedParallelism(1)
    private val mutable = MutableStateFlow(NativeMeetingState())
    val state: StateFlow<NativeMeetingState> = mutable.asStateFlow()
    private var session: Session? = null
    private var running = false
    private val subscriptions = SubscriptionChoices(autoSubscribe)
    private val routes = SystemAudioRoutes(app)
    val audioRoutes: StateFlow<RouteState> = routes.state
    suspend fun selectRoute(route: Route) = withContext(Dispatchers.Main.immediate) { routes.select(route) }

    suspend fun run(): End = withContext(lane) {
        check(!running) { "会议正在运行" }
        running = true
        mutable.value = NativeMeetingState()
        var end = End.Disconnected
        try {
            val ticket = tickets()
            signals.open(ticket.url) {
                val link = this
                withContext(lane) {
                    coroutineScope {
                        val attempt = Session(this, link)
                        session = attempt
                        try { end = attempt.use(ticket) } finally {
                            session = null
                            attempt.close()
                        }
                    }
                }
            }
        } catch (e: MeetingTicketDenied) {
            end = e.end
        } catch (_: TimeoutCancellationException) {
            end = End.Disconnected
        } catch (e: CancellationException) {
            end = End.Closed
            throw e
        } catch (_: Exception) {
            end = End.Disconnected
        } finally {
            running = false
            if (end != End.Disconnected) subscriptions.clear()
            mutable.value = NativeMeetingState(end = end)
        }
        end
    }

    /** 完成 SDP 协商后返回；未入会、无发布权限、采集错误都会失败。 */
    suspend fun publish(source: MeetingSource, capture: MeetingCapture? = null) {
        require((capture == null) == (source == MeetingSource.Microphone))
        withContext(lane) { requireSession().publish(source, capture) }
    }

    suspend fun stopPublishing(source: MeetingSource) = withContext(lane) { session?.stopPublishing(source); Unit }

    /** 在系统刚刚同意后从可见界面调用；挂起到本次共享结束，取消协程也会停止共享。 */
    suspend fun shareScreen(resultCode: Int, resultData: Intent, width: Int = 1280, height: Int = 720, fps: Int = 15) {
        require(resultCode == Activity.RESULT_OK) { "用户未授权屏幕共享" }
        withContext(lane) {
            requireSession().shareScreen { stopped ->
                MeetingCapture(width, height, fps) {
                    ScreenCapturerAndroid(resultData, object : MediaProjection.Callback() {
                        override fun onStop() { stopped.complete(Unit) }
                    })
                }
            }
        }
    }

    /** 按需订阅，或停止指定轨。可恢复断线期间仍可对上次名单中的远端轨停止接收。 */
    suspend fun subscribe(trackId: String, enabled: Boolean = true): Unit = withContext(lane) {
        if (!enabled && subscriptions.stopIfKnown(trackId)) {
            session?.stopReceiving(trackId)
            return@withContext
        }
        val active = requireSession()
        if (enabled) active.subscribe(trackId)
    }

    /** 仅替换指定视频轨的接收连接；未声明该层时沿用默认流。 */
    suspend fun subscribe(trackId: String, layer: MeetingVideoLayer?): Unit = withContext(lane) {
        requireSession().subscribe(trackId, layer, chooseMode = true)
    }

    suspend fun preferredVideoLayer(trackId: String) = withContext(lane) { subscriptions.preferred(trackId) }

    /** 一条视频轨可绑定一个渲染目标。更换、解绑及轨结束时，SDK 会先移除旧目标。 */
    suspend fun setVideoSink(trackId: String, sink: VideoSink?) = withContext(lane) { session?.bind(trackId, sink); Unit }

    /** 可选本地视频预览。SDK 只在用户主动开启源时附加渲染目标。 */
    suspend fun setLocalVideoSink(source: MeetingSource, sink: VideoSink?) = withContext(lane) {
        require(source != MeetingSource.Microphone)
        session?.bindLocal(source, sink)
        Unit
    }

    private fun requireSession() = checkNotNull(session?.takeIf { mutable.value.identity != null }) { "尚未加入会议" }

    private inner class Operation(val src: MeetingSource, val trackId: String?, val pipe: MeetingMedia.Pipe, val layer: MeetingVideoLayer?, val sid: String?) {
        var id = pipe.id
        var answer = CompletableDeferred<String?>()
        val ready = CompletableDeferred<Unit>()
        val ended = CompletableDeferred<Unit>()
        var actualLayer = layer
        var adaptation: Job? = null
        var work: Job? = null
        var grace: Job? = null
        var connectedAt: Long? = null
        var sent = false
        var active = false
        var publishWaiters = 0
        var publishAccepted = false
    }

    private inner class Session(private val scope: CoroutineScope, private val link: SignalLink) {
        private val output = Mutex()
        private val parallel = Semaphore(4)
        private val operations = mutableMapOf<String, Operation>()
        private val automaticLayers = mutableMapOf<String, AutomaticVideoLayer>()
        private val retries = mutableMapOf<String, Int>()
        private val backoff = mutableMapOf<String, Deferred<Operation?>>()
        private val sinks = mutableMapOf<String, VideoSink>()
        private val previews = mutableMapOf<MeetingSource, VideoSink>()
        private val media = MeetingMedia(app, ice, sharedEgl) {
            scope.launch { local(MeetingSource.Microphone)?.let { drop(it, true, "麦克风不可用") } }
        }
        private var heartbeat: Job? = null
        private val levels = SpeakerLevels()
        private var hearing: Job? = null
        private var receptionReports = false
        private var videoLayers = false
        private var screenStop: CompletableDeferred<Unit>? = null
        private var done = false

        suspend fun use(ticket: MeetingTicket): End {
            send(message("join").put("token", ticket.token))
            val joined = withTimeoutOrNull(15_000) { read() } ?: return End.Disconnected
            if (joined.getString("type") == "leave") return reason(joined)
            require(joined.getString("type") == "joined")
            receptionReports = joined.optBoolean("receptionReports")
            videoLayers = joined.optBoolean("videoLayers")
            val identity = joined.required("identity")
            subscriptions.join(identity)
            mutable.value = NativeMeetingState(identity = identity, sid = joined.required("sid"))
            withContext(Dispatchers.Main.immediate) {
                routes.open { scope.launch { stopPublishing(MeetingSource.Microphone) } }
            }
            heartbeat = scope.launch {
                while (!done) { delay(20_000); if (!done) send(message("ping")) }
            }
            while (true) {
                val m = withTimeoutOrNull(75_000) { read() } ?: return End.Disconnected
                when (m.getString("type")) {
                    "leave" -> return reason(m)
                    "pong" -> Unit
                    "state" -> roster(m.getJSONArray("participants"))
                    "answer" -> operations[m.getString("id")]?.let { op ->
                        op.actualLayer = MeetingVideoLayer.entries.find { it.wire == m.optString("layer") } ?: op.layer
                        op.answer.complete(m.required("sdp"))
                    }
                    "drop", "error" -> operations[m.getString("id")]?.let { op ->
                        if (m.getString("type") == "error" && fallBackFromProbe(op, false)) return@let
                        if (m.getString("type") == "error" && m.optString("reason") == "busy" && !op.answer.isCompleted) {
                            op.answer.complete(null)
                        } else if (m.getString("type") == "error" && m.optString("reason") in setOf("transport_failed", "connect_timeout", "busy")) {
                            transportFailed(op, false, m.getString("reason"))
                        } else {
                            if (m.getString("type") == "error") op.trackId?.let { retries[it] = RETRY_LIMIT + 1 }
                            drop(op, false, if (m.getString("type") == "error") m.optString("reason", "媒体被拒绝") else null)
                        }
                    }
                    else -> error("未知信令")
                }
            }
        }

        private suspend fun read(): JSONObject? = link.receive()?.let(::JSONObject)
        private suspend fun send(m: JSONObject) = output.withLock { link.send(m.toString()) }
        private fun local(src: MeetingSource) = operations.values.firstOrNull { it.trackId == null && it.src == src }
        private fun remote(id: String) = operations.values.firstOrNull { it.trackId == id }

        suspend fun publish(src: MeetingSource, capture: MeetingCapture?) {
            check(src != MeetingSource.Screen || screenStop == null) { "屏幕共享已启动" }
            val op = local(src) ?: start(src, null, capture)
            op.publishWaiters++
            try {
                op.ready.await()
                op.publishAccepted = true
            } finally {
                op.publishWaiters--
                // 最后一个调用者取消开启操作时，一并撤消排队或已经启动的硬件采集。
                if (op.publishWaiters == 0 && !op.publishAccepted && operations[op.id] === op) {
                    releasePublishing(op)
                }
            }
        }
        suspend fun stopPublishing(src: MeetingSource) {
            if (src == MeetingSource.Screen) screenStop?.complete(Unit)
            local(src)?.let { drop(it, true, null) }
        }

        suspend fun shareScreen(capture: (CompletableDeferred<Unit>) -> MeetingCapture) {
            check(screenStop == null && local(MeetingSource.Screen) == null) { "屏幕共享已启动" }
            val stopped = CompletableDeferred<Unit>()
            screenStop = stopped
            try {
                withProjectionService(app, stopped) {
                    withContext(lane) {
                        if (!stopped.isCompleted && !done) {
                            val op = start(MeetingSource.Screen, null, capture(stopped))
                            try {
                                select<Unit> { stopped.onAwait { }; op.ready.onAwait { } }
                                select<Unit> { stopped.onAwait { }; op.ended.onAwait { } }
                            } finally { releasePublishing(op) }
                        }
                    }
                }
            } finally { screenStop = null }
        }

        // 先关闭本地设备；发送 drop 可能被网络阻塞，交给仍在运行的会议信令协程。
        private suspend fun releasePublishing(op: Operation) {
            if (operations[op.id] !== op) return
            drop(op, false, null)
            if (op.sent && !done) scope.launch { send(message("drop").put("id", op.id)) }
        }

        private fun remoteTrack(id: String) = mutable.value.participants.asSequence().filter { it.identity != mutable.value.identity }
            .flatMap { it.tracks.asSequence() }.firstOrNull { it.id == id }

        private fun requested(track: MeetingTrack) = subscriptions.layer(track, automaticLayers[track.id]?.target ?: MeetingVideoLayer.High)

        suspend fun subscribe(id: String, layer: MeetingVideoLayer? = null, chooseMode: Boolean = false) {
            val t = requireNotNull(remoteTrack(id)) { "远端轨已消失" }
            require(!chooseMode || t.source != MeetingSource.Microphone) { "音轨不支持视频分层" }
            subscriptions.set(id, true)
            if (chooseMode && subscriptions.preferred(id) != layer) {
                val previous = requested(t)
                subscriptions.prefer(id, layer)
                automaticLayers.remove(id)
                if (previous != requested(t)) stopReceiving(id)
                else remote(id)?.takeIf { it.active }?.let { adapt(it, t) }
            }
            check(!done && subscriptions.wants(id) && remoteTrack(id) != null) { "媒体订阅已取消" }
            var op = remote(id) ?: backoff[id]?.let { checkNotNull(it.await()) { "媒体订阅已取消" } } ?: run {
                check(retries.getOrDefault(id, 0) <= RETRY_LIMIT) { "请重新选择媒体轨" }
                start(t.source, id, null)
            }
            while (true) {
                try { op.ready.await(); return }
                catch (e: IllegalStateException) {
                    if (e is CancellationException) throw e
                    op = backoff[id]?.await() ?: throw e
                }
            }
        }

        private fun clearRetry(id: String) {
            backoff.remove(id)?.cancel()
            retries.remove(id)
        }

        suspend fun stopReceiving(id: String) { automaticLayers.remove(id); clearRetry(id); remote(id)?.let { drop(it, true, null) } }

        fun bind(id: String, sink: VideoSink?) {
            if (sink != null) {
                // UI 绑定视图时，上一帧名单中的轨可能已经结束。
                if (mutable.value.participants.none { p -> p.identity != mutable.value.identity && p.tracks.any { it.id == id && it.source != MeetingSource.Microphone } }) return
                sinks[id] = sink
            } else sinks.remove(id)
            remote(id)?.pipe?.bind(sink)
        }

        fun bindLocal(src: MeetingSource, sink: VideoSink?) {
            if (sink == null) previews.remove(src) else previews[src] = sink
            local(src)?.pipe?.bind(sink)
        }

        private suspend fun roster(array: JSONArray) {
            val seen = mutableSetOf<String>()
            val identities = mutableSetOf<String>()
            val members = (0 until array.length()).map { i ->
                val p = array.getJSONObject(i)
                val id = p.required("identity")
                require(identities.add(id))
                val tracks = p.getJSONArray("tracks")
                MeetingParticipant(id, p.optString("name"), p.required("sid"), (0 until tracks.length()).map { j ->
                    val t = tracks.getJSONObject(j)
                    val trackId = t.required("id")
                    require(seen.add(trackId))
                    val declared = t.optJSONArray("layers")
                    val layers = (0 until (declared?.length() ?: 0)).mapNotNull { i -> MeetingVideoLayer.entries.find { it.wire == declared?.optString(i) } }
                    MeetingTrack(trackId, MeetingSource.entries.single { it.wire == t.getString("source") }, layers)
                })
            }
            mutable.value = mutable.value.copy(participants = members)
            val remoteTracks = members.asSequence().filter { it.identity != mutable.value.identity }
                .flatMap { it.tracks.asSequence() }.associateBy { it.id }
            for (id in retries.keys.toList()) if (id !in remoteTracks) clearRetry(id)
            automaticLayers.keys.retainAll(remoteTracks.values.filter { it.layers.size == 2 }.map { it.id }.toSet())
            for (op in operations.values.toList()) if (op.trackId != null) {
                val track = remoteTracks[op.trackId]
                if (track == null || requested(track) != op.layer) drop(op, true, null)
                else if (op.active) adapt(op, track)
            }
            sinks.keys.retainAll(remoteTracks.keys)
            subscriptions.retain(remoteTracks.keys)
            for (t in remoteTracks.values) {
                if (subscriptions.wants(t.id) && remote(t.id) == null && t.id !in backoff && retries.getOrDefault(t.id, 0) <= RETRY_LIMIT) start(t.source, t.id, null)
            }
        }

        private fun resetAfterStableConnection(op: Operation) {
            val since = op.connectedAt
            if (since != null && op.trackId != null && SystemClock.elapsedRealtime() - since >= 10_000) retries.remove(op.trackId)
            op.connectedAt = null
        }

        private suspend fun connectionChanged(op: Operation, state: PeerConnection.PeerConnectionState) {
            if (done || operations[op.id] !== op) return
            when (state) {
                PeerConnection.PeerConnectionState.CONNECTED -> {
                    if (op.connectedAt == null) op.connectedAt = SystemClock.elapsedRealtime()
                    op.grace?.cancel(); op.grace = null
                }
                PeerConnection.PeerConnectionState.DISCONNECTED -> {
                    resetAfterStableConnection(op)
                    silence(op)
                    if (op.grace == null) op.grace = scope.launch {
                        delay(8_000)
                        op.grace = null
                        transportFailed(op, true, "媒体连接中断")
                    }
                }
                PeerConnection.PeerConnectionState.FAILED, PeerConnection.PeerConnectionState.CLOSED -> transportFailed(op, true, "媒体连接失败")
                else -> Unit
            }
        }

        private suspend fun fallBackFromProbe(op: Operation, notify: Boolean, cancelWork: Boolean = true): Boolean {
            val id = op.trackId ?: return false
            if (done || operations[op.id] !== op || op.layer != MeetingVideoLayer.High || !subscriptions.wants(id) ||
                subscriptions.preferred(id) != null || remoteTrack(id)?.layers?.size != 2 || automaticLayers[id]?.failedProbe() != true) return false
            drop(op, notify, null, cancelWork)
            if (!done && subscriptions.wants(id) && remoteTrack(id) != null && remote(id) == null) start(op.src, id, null)
            return true
        }

        private suspend fun transportFailed(op: Operation, notify: Boolean, error: String, cancelWork: Boolean = true) {
            if (done || operations[op.id] !== op || fallBackFromProbe(op, notify, cancelWork)) return
            resetAfterStableConnection(op)
            val id = op.trackId
            if (id != null && subscriptions.wants(id)) {
                val attempt = retries.getOrDefault(id, 0) + 1
                retries[id] = attempt
                if (attempt <= RETRY_LIMIT) {
                    val source = op.src
                    backoff[id] = scope.async {
                        delay(500L shl (attempt - 1))
                        backoff.remove(id)
                        if (!done && subscriptions.wants(id) && mutable.value.participants.any { p -> p.tracks.any { it.id == id } })
                            start(source, id, null) else null
                    }
                    drop(op, notify, null, cancelWork)
                    return
                }
            }
            drop(op, notify, error, cancelWork)
        }

        private fun start(src: MeetingSource, track: String?, capture: MeetingCapture?): Operation {
            val id = UUID.randomUUID().toString()
            val layer = track?.let(::remoteTrack)?.let(::requested)
            val op = Operation(src, track, media.Pipe(id, src, track == null), layer, if (track == null) mutable.value.sid else
                mutable.value.participants.firstOrNull { p -> p.tracks.any { it.id == track } }?.sid)
            operations[id] = op
            val started = SystemClock.elapsedRealtime()
            op.work = scope.launch {
                try {
                    parallel.withPermit {
                        withTimeout(30_000) {
                            val sdp = op.pipe.offer(capture, videoLayers) { state -> scope.launch { connectionChanged(op, state) } }
                            negotiate(op, sdp)
                            op.pipe.bind(if (track == null) previews[src] else sinks[track])
                        }
                    }
                    op.active = true
                    refresh()
                    op.ready.complete(Unit)
                    if (src == MeetingSource.Microphone) listen()
                    track?.let(::remoteTrack)?.let { adapt(op, it) }
                } catch (_: TimeoutCancellationException) {
                    transportFailed(op, true, "媒体协商超时", cancelWork = false)
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Exception) {
                    if (fallBackFromProbe(op, true, cancelWork = false)) return@launch
                    if (operations[op.id] === op && track != null) retries[track] = RETRY_LIMIT + 1
                    drop(op, true, "媒体协商失败", cancelWork = false)
                }
                if (op.active && track != null && receptionReports) observeFirst(op, started)
            }
            return op
        }

        private fun adapt(op: Operation, track: MeetingTrack) {
            if (subscriptions.preferred(track.id) != null || track.layers.size != 2 || op.layer == null) {
                op.adaptation?.cancel(); op.adaptation = null; return
            }
            if (op.adaptation != null) return
            val policy = automaticLayers.getOrPut(track.id) { AutomaticVideoLayer() }
            policy.resetWindows()
            op.adaptation = scope.launch {
                var previous: VideoReception? = null
                var lastAt = SystemClock.elapsedRealtime()
                while (true) {
                    delay(1000)
                    val measured = op.pipe.videoReception()
                    val sample = if (op.connectedAt == null) null else measured ?: VideoReception(0, 0, 0, 0, "")
                    val now = SystemClock.elapsedRealtime()
                    if (now - lastAt > 2500) previous = null
                    lastAt = now
                    if (operations[op.id] !== op || automaticLayers[track.id] !== policy) return@launch
                    if (policy.observe(previous, sample, track.source == MeetingSource.Screen)) {
                        op.adaptation = null
                        drop(op, true, null)
                        if (!done && subscriptions.wants(track.id) && remoteTrack(track.id) != null && remote(track.id) == null) start(track.source, track.id, null)
                        return@launch
                    }
                    previous = sample
                }
            }
        }

        /** 一个协程轮流读所有麦克风。没有麦克风时结束，没人收集状态时挂起。 */
        private fun listen() {
            if (hearing != null) return
            hearing = scope.launch {
                while (true) {
                    if (mutable.subscriptionCount.value == 0) {
                        levels.clear(); reportSpeakers()
                        mutable.subscriptionCount.first { it > 0 }
                    }
                    val microphones = operations.values.filter { it.active && it.src == MeetingSource.Microphone }
                    if (microphones.isEmpty()) { hearing = null; return@launch }
                    for (op in microphones) {
                        if (operations[op.id] !== op || op.connectedAt == null || op.sid == null) continue
                        // 读的时候连接可能关掉，不能一直等它的结果。
                        val level = withTimeoutOrNull(500) { op.pipe.audioLevel() } ?: 0.0
                        if (operations[op.id] === op && op.connectedAt != null) levels.hear(op.sid, level, SystemClock.elapsedRealtime())
                    }
                    reportSpeakers()
                    delay(SpeakerLevels.interval(microphones.size))
                }
            }
        }

        private fun silence(op: Operation) {
            if (op.src != MeetingSource.Microphone || op.sid == null) return
            levels.silence(op.sid)
            reportSpeakers()
        }

        private fun reportSpeakers() {
            val now = levels.speaking
            if (now != mutable.value.speaking) mutable.value = mutable.value.copy(speaking = now)
        }

        private suspend fun observeFirst(op: Operation, started: Long) {
            val remaining = 30_000 - (SystemClock.elapsedRealtime() - started)
            try {
                withTimeoutOrNull(remaining) {
                    val frameAt = if (op.src != MeetingSource.Microphone) op.pipe.firstVideoFrame() else null
                    while (operations[op.id] === op) {
                        val path = op.pipe.receivedPath()
                        val ms = (frameAt ?: SystemClock.elapsedRealtime()) - started
                        if (ms > 30_000 || operations[op.id] !== op) break
                        if (path != null) {
                            op.pipe.milestone("first-media")
                            send(message("first-media").put("id", op.id).put("first", JSONObject().put("elapsedMs", ms).put("path", path)))
                            break
                        }
                        delay(if (ms < 3000) 200 else 1000)
                    }
                }
            } catch (e: CancellationException) { throw e }
            catch (_: Exception) { /* 诊断不可用时仍继续通话。 */ }
        }

        private suspend fun negotiate(op: Operation, sdp: String) {
            // busy 表示节点尚未创建媒体轨，可以复用尚无 answer 的本地 offer。
            var backoff = 250L
            repeat(5) { attempt ->
                val m = if (op.trackId == null) message("publish").put("source", op.src.wire) else message("subscribe").put("track", op.trackId)
                op.layer?.let { m.put("layer", it.wire) }
                op.sent = true
                send(m.put("id", op.id).put("sdp", sdp))
                val answer = op.answer.await()
                if (answer != null) { op.pipe.answer(answer); return }
                op.sent = false
                if (attempt == 4) error("节点繁忙")
                // 使用新操作 ID；晚到的旧响应无法关联到本次尝试。
                operations.remove(op.id)
                op.id = UUID.randomUUID().toString()
                op.answer = CompletableDeferred()
                operations[op.id] = op
                delay(backoff + Random.nextLong(backoff))
                backoff *= 2
            }
        }

        private fun refresh() {
            val active = operations.values.filter { it.active }
            mutable.value = mutable.value.copy(publishing = active.filter { it.trackId == null }.map { it.src }.toSet(), receiving = active.mapNotNull { it.trackId }.toSet(),
                receivingLayers = active.mapNotNull { op -> op.trackId?.let { id -> op.actualLayer?.let { id to it } } }.toMap())
        }

        private suspend fun drop(op: Operation, notify: Boolean, error: String?, cancelWork: Boolean = true) {
            if (operations.remove(op.id) == null) return
            op.grace?.cancel(); op.adaptation?.cancel()
            if (cancelWork) op.work?.cancel()
            op.ready.completeExceptionally(IllegalStateException(error ?: "媒体轨已关闭"))
            op.pipe.close()
            op.ended.complete(Unit)
            refresh()
            silence(op)
            if (error != null) mutable.value = mutable.value.copy(mediaError = error)
            if (!done && notify && op.sent) send(message("drop").put("id", op.id))
        }

        suspend fun close() = withContext(NonCancellable + lane) {
            done = true
            backoff.values.forEach { it.cancel() }; backoff.clear(); retries.clear()
            screenStop?.complete(Unit)
            heartbeat?.cancel()
            hearing?.cancel()
            levels.clear(); reportSpeakers()
            for (op in operations.values.toList()) drop(op, false, null)
            automaticLayers.clear()
            sinks.clear()
            previews.clear()
            try { media.close() } finally { withContext(Dispatchers.Main.immediate) { routes.close() } }
        }
    }
}

private const val RETRY_LIMIT = 3

private fun message(type: String): JSONObject = JSONObject().put("type", type)
private fun JSONObject.required(key: String): String = getString(key).also { require(it.isNotBlank()) }
private fun reason(m: JSONObject): End = when (m.optString("reason")) {
    "removed" -> End.Removed
    "closed" -> End.Closed
    "ended" -> End.Ended
    "replaced" -> End.Replaced
    "waiting" -> End.Waiting
    "unauthorized" -> End.Unauthorized
    else -> End.Disconnected
}
