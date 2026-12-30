package dev.luminyra.parley.voice

import androidx.test.platform.app.InstrumentationRegistry
import dev.luminyra.parley.HttpMeetingTicketSource
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import io.ktor.client.engine.okhttp.OkHttp
import java.net.HttpURLConnection
import java.net.URL
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Test

/** TURN 上行整形。逐次确认当前接收层和解码器输出，同时接收另一条麦克风轨。 */
class ManagedAdaptiveTest {
    @Test fun adaptsCamera() = runBlocking {
        val url = InstrumentationRegistry.getArguments().getString("tickets").orEmpty()
        assumeTrue("由自动选层互通测试启动", url.isNotEmpty())
        val app = InstrumentationRegistry.getInstrumentation().targetContext
        val http = parleyHttp(OkHttp.create())
        val tickets = HttpMeetingTicketSource(http, url) { "local-test-member" }
        val call = NativeMeeting(app, tickets::fetch, WebSocketSignals(http))
        val job = async { call.run() }
        try {
            val camera = withTimeout(30_000) {
                call.state.first { state -> state.participants.any { it.identity == "host" && it.tracks.any { t -> t.source == MeetingSource.Camera } } }
                    .participants.single { it.identity == "host" }.tracks.single { it.source == MeetingSource.Camera }.id
            }
            val sid = call.state.value.sid
            fun post(path: String) {
                val conn = URL(url.substringBeforeLast('/') + "/" + path).openConnection() as HttpURLConnection
                try {
                    conn.requestMethod = "POST"; conn.connectTimeout = 5_000; conn.readTimeout = 15_000
                    assertEquals(path, if (path == "restore") 200 else 204, conn.responseCode)
                } finally { conn.disconnect() }
            }
            suspend fun decoded(layer: MeetingVideoLayer, width: Int, height: Int) = withTimeout(40_000) {
                call.state.first { it.receivingLayers[camera] == layer }
                val frame = CompletableDeferred<Unit>()
                call.setVideoSink(camera) {
                    if (it.buffer.width == width && it.buffer.height == height && call.state.value.receivingLayers[camera] == layer) frame.complete(Unit)
                }
                frame.await()
                post("decoded/" + layer.wire)
            }
            decoded(MeetingVideoLayer.High, 640, 360)
            call.subscribe(camera, MeetingVideoLayer.High)
            post("impair")
            repeat(5) {
                delay(1000)
                assertEquals(MeetingVideoLayer.High, call.preferredVideoLayer(camera))
                assertEquals(MeetingVideoLayer.High, call.state.value.receivingLayers[camera])
            }
            call.subscribe(camera, null)
            assertEquals(null, call.preferredVideoLayer(camera))
            decoded(MeetingVideoLayer.Low, 320, 180)
            post("restore")
            decoded(MeetingVideoLayer.High, 640, 360)
            assertEquals(sid, call.state.value.sid)
        } finally { job.cancelAndJoin(); http.close() }
    }
}
