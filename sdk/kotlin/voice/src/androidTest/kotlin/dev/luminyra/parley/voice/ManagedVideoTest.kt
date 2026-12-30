package dev.luminyra.parley.voice

import android.util.Log
import androidx.test.platform.app.InstrumentationRegistry
import dev.luminyra.parley.End
import dev.luminyra.parley.HttpMeetingTicketSource
import dev.luminyra.parley.SignalLink
import dev.luminyra.parley.Signals
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import io.ktor.client.engine.okhttp.OkHttp
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.selects.select
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assume.assumeTrue
import org.junit.Test

/** 浏览器发送合成相机帧，模拟器实际解码并交付 renderer，节点须收到 SDK 首帧上报。 */
class ManagedVideoTest {
    @Test fun receivesCamera() = runBlocking {
        val url = InstrumentationRegistry.getArguments().getString("tickets").orEmpty()
        assumeTrue("由受管视频互通测试启动", url.isNotEmpty())
        val app = InstrumentationRegistry.getInstrumentation().targetContext
        val http = parleyHttp(OkHttp.create())
        val tickets = HttpMeetingTicketSource(http, url) { "local-test-member" }
        val rejoin = Log.isLoggable("ParleyRejoinTest", Log.DEBUG)
        val stopInGap = Log.isLoggable("ParleyGapStopTest", Log.DEBUG)
        val weakMedia = Log.isLoggable("ParleyWeakMedia", Log.DEBUG)
        val layers = Log.isLoggable("ParleyVideoLayers", Log.DEBUG)
        val attempts = AtomicInteger()
        val blocked = AtomicReference<String?>()
        val current = AtomicReference<String?>()
        val injectedError = AtomicReference<String?>()
        val timeoutNextAnswer = java.util.concurrent.atomic.AtomicBoolean()
        val liveLink = CompletableDeferred<SignalLink>()
        val disconnect = CompletableDeferred<Unit>()
        val resumedSubscribe = CompletableDeferred<Unit>()
        val sockets = WebSocketSignals(http)
        val links = if (weakMedia) Signals { endpoint, use ->
            sockets.open(endpoint) {
                val link = this
                check(liveLink.complete(link)) { "单轨失败不应重开信令" }
                object : SignalLink by link {
                    override suspend fun send(text: String) {
                        val m = JSONObject(text)
                        if (m.getString("type") == "subscribe") {
                            val id = m.getString("id")
                            current.set(id)
                            if (attempts.incrementAndGet() == 1) blocked.set(id)
                            if (blocked.get() == id) stripCandidates(m)
                        }
                        link.send(m.toString())
                    }
                    override suspend fun receive(): String? {
                        val m = link.receive()?.let(::JSONObject) ?: return null
                        val id = m.optString("id")
                        if (m.getString("type") == "answer" && timeoutNextAnswer.compareAndSet(true, false)) {
                            link.send(JSONObject().put("type", "drop").put("id", id).toString())
                            return JSONObject().put("type", "error").put("id", id).put("reason", "connect_timeout").toString()
                        }
                        if (m.getString("type") == "answer" && blocked.get() == id) stripCandidates(m)
                        if (m.getString("type") == "drop" && injectedError.get() == id) {
                            injectedError.set(null)
                            m.put("type", "error").put("reason", "transport_failed")
                        }
                        return m.toString()
                    }
                }.use()
            }
        } else if (!rejoin && !layers) sockets else Signals { endpoint, use ->
            sockets.open(endpoint) {
                if (!disconnect.isCompleted) withDisconnect(this, disconnect).use()
                else {
                    val link = this
                    object : SignalLink by link {
                        override suspend fun send(text: String) {
                            if (JSONObject(text).getString("type") == "subscribe") resumedSubscribe.complete(Unit)
                            link.send(text)
                        }
                    }.use()
                }
            }
        }
        val call = NativeMeeting(app, tickets::fetch, links, autoSubscribe = !rejoin || stopInGap)
        var job = async { call.run() }
        try {
            if (rejoin) {
                withTimeout(30_000) {
                    val track = call.state.first { state -> state.participants.any { p -> p.tracks.isNotEmpty() } }
                        .participants.flatMap { it.tracks }.single()
                    if (!stopInGap) call.subscribe(track.id)
                    awaitRendered(call)
                    disconnect.complete(Unit)
                    assertEquals(End.Disconnected, job.await())
                    if (stopInGap) call.subscribe(track.id, false)
                }
                job = async { call.run() }
            }
            withTimeout(if (weakMedia) 50_000 else 30_000) {
                if (rejoin) call.state.first { it.identity != null }
                if (stopInGap) {
                    val track = call.state.first { state -> state.participants.any { p -> p.tracks.isNotEmpty() } }
                        .participants.flatMap { it.tracks }.single()
                    assertNull("已在断线期间取消的轨不应发送订阅", withTimeoutOrNull(5_000) { resumedSubscribe.await() })
                    call.subscribe(track.id)
                    check(resumedSubscribe.isCompleted)
                }
                awaitRendered(call)
            }
            if (weakMedia) {
                val sid = call.state.value.sid
                val track = call.state.value.receiving.single()
                assertEquals(2, attempts.get())
                suspend fun loseTrack() {
                    val id = checkNotNull(current.get())
                    injectedError.set(id)
                    liveLink.await().send(JSONObject().put("type", "drop").put("id", id).toString())
                    withTimeout(3_000) { call.state.first { it.receiving.isEmpty() } }
                }
                // 连接稳定后，之前 ICE 一次失败不再占用新一轮三次恢复机会。
                delay(11_000)
                repeat(3) {
                    loseTrack()
                    withTimeout(15_000) { awaitRendered(call) }
                }
                loseTrack()
                withTimeout(3_000) { call.state.first { it.mediaError == "transport_failed" } }
                delay(800)
                assertEquals(5, attempts.get())
                // 显式重选打开新预算，退避期间取消则不能再次建轨。
                call.subscribe(track, false)
                call.subscribe(track)
                withTimeout(15_000) { awaitRendered(call) }
                loseTrack()
                call.subscribe(track, false)
                delay(1_000)
                assertEquals(6, attempts.get())
                assertEquals(sid, call.state.value.sid)
                timeoutNextAnswer.set(true)
                withTimeout(15_000) { call.subscribe(track) }
                withTimeout(15_000) { awaitRendered(call) }
                assertEquals(8, attempts.get())
            }
            if (layers) {
                val camera = withTimeout(10_000) { call.state.first { state ->
                    state.participants.flatMap { it.tracks }.any { it.layers == listOf(MeetingVideoLayer.Low, MeetingVideoLayer.High) }
                } }.participants.flatMap { it.tracks }.single()
                suspend fun expectFrame(width: Int, height: Int) = withTimeout(15_000) {
                    call.state.first { camera.id in it.receiving }
                    val decoded = CompletableDeferred<Unit>()
                    call.setVideoSink(camera.id) { if (it.buffer.width == width && it.buffer.height == height) decoded.complete(Unit) }
                    decoded.await()
                }
                expectFrame(640, 360)
                call.subscribe(camera.id, MeetingVideoLayer.Low)
                expectFrame(320, 180)
                val firstSid = call.state.value.sid
                disconnect.complete(Unit)
                assertEquals(End.Disconnected, job.await())
                job = async { call.run() }
                expectFrame(320, 180)
                check(call.state.value.sid != firstSid)
                call.subscribe(camera.id, MeetingVideoLayer.High)
                expectFrame(640, 360)
                call.subscribe(camera.id, MeetingVideoLayer.Low)
                expectFrame(320, 180)
                call.subscribe(camera.id, false)
                call.subscribe(camera.id)
                expectFrame(640, 360)
            }
            val connection = URL(url.replace("/member", "/observed")).openConnection() as HttpURLConnection
            try {
                connection.requestMethod = "POST"
                connection.readTimeout = 30_000
                assertEquals(204, connection.responseCode)
            } finally { connection.disconnect() }
        } finally {
            job.cancelAndJoin()
            http.close()
        }
    }

    private fun stripCandidates(m: JSONObject) {
        val lines = m.getString("sdp").lineSequence()
        m.put("sdp", lines.filterNot { it.startsWith("a=candidate:") }.joinToString("\r\n"))
    }

    private suspend fun awaitRendered(call: NativeMeeting) {
        val state = call.state.first { it.receiving.isNotEmpty() || it.end != null || it.mediaError != null }
        check(state.receiving.size == 1) { "接收失败：${state.end} / ${state.mediaError}" }
        val frame = CompletableDeferred<Unit>()
        call.setVideoSink(state.receiving.single()) { if (it.buffer.width > 0 && it.buffer.height > 0) frame.complete(Unit) }
        frame.await()
    }

    // 模拟活动 WebSocket 读到 EOF；离开 open 后原 socket 关闭，下次 run 走真实新连接。
    private fun withDisconnect(link: SignalLink, disconnect: CompletableDeferred<Unit>) = object : SignalLink by link {
        override suspend fun receive(): String? = coroutineScope {
            val read = async { link.receive() }
            try { select { disconnect.onAwait { null }; read.onAwait { it } } }
            finally { read.cancel() }
        }
    }
}
