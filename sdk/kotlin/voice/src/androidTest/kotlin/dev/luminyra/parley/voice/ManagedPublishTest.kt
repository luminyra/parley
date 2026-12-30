package dev.luminyra.parley.voice

import android.content.Context
import androidx.test.platform.app.InstrumentationRegistry
import dev.luminyra.parley.HttpMeetingTicketSource
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import io.ktor.client.engine.okhttp.OkHttp
import java.net.HttpURLConnection
import java.net.URL
import java.util.Timer
import java.util.TimerTask
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.webrtc.CapturerObserver
import org.webrtc.JavaI420Buffer
import org.webrtc.SurfaceTextureHelper
import org.webrtc.VideoCapturer
import org.webrtc.VideoFrame

/** 采集器产生测试图，不要求 CAMERA/MediaProjection 权限。真实 SDK 编码后由 Chromium 解码。 */
class ManagedPublishTest {
    @Test fun publishesLayers() = runBlocking {
        val url = InstrumentationRegistry.getArguments().getString("tickets").orEmpty()
        assumeTrue(url.isNotEmpty())
        val http = parleyHttp(OkHttp.create())
        val tickets = HttpMeetingTicketSource(http, url) { "local-test-host" }
        val call = NativeMeeting(InstrumentationRegistry.getInstrumentation().targetContext, tickets::fetch, WebSocketSignals(http))
        val job = async { call.run() }
        try {
            withTimeout(15_000) { call.state.first { it.identity != null } }
            for (source in listOf(MeetingSource.Camera, MeetingSource.Screen)) {
                withTimeout(30_000) { call.publish(source, MeetingCapture { TestCapturer(source == MeetingSource.Screen) }) }
                val observed = URL(url.replace("/host", "/await/" + source.wire)).openConnection() as HttpURLConnection
                try {
                    observed.requestMethod = "POST"
                    observed.readTimeout = 35_000
                    assertEquals(source.wire, 204, observed.responseCode)
                } finally { observed.disconnect() }
                call.stopPublishing(source)
            }
        } finally { job.cancelAndJoin(); http.close() }
    }

    private class TestCapturer(private val screen: Boolean) : VideoCapturer {
        private lateinit var observer: CapturerObserver
        private var timer: Timer? = null
        override fun initialize(helper: SurfaceTextureHelper, context: Context, observer: CapturerObserver) { this.observer = observer }
        override fun startCapture(width: Int, height: Int, framerate: Int) {
            observer.onCapturerStarted(true)
            val pixels = ByteArray(width * height)
            var shade: Byte = 0
            val clock = Timer("ParleyTestFrames", true)
            timer = clock
            clock.scheduleAtFixedRate(object : TimerTask() { override fun run() {
                val buffer = JavaI420Buffer.allocate(width, height)
                pixels.fill(shade); shade = (shade + 7).toByte(); buffer.dataY.put(pixels)
                val frame = VideoFrame(buffer, 0, System.nanoTime())
                try { observer.onFrameCaptured(frame) } finally { frame.release() }
            } }, 0, 1000L / framerate)
        }
        override fun stopCapture() { timer?.cancel(); timer = null; observer.onCapturerStopped() }
        override fun changeCaptureFormat(width: Int, height: Int, framerate: Int) = Unit
        override fun dispose() = Unit
        override fun isScreencast() = screen
    }
}
