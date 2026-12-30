package dev.luminyra.parley.voice

import android.media.AudioManager
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.ComposeTimeoutException
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.v2.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.test.platform.app.InstrumentationRegistry
import dev.luminyra.parley.CuttableSignals
import dev.luminyra.parley.HttpTicketSource
import dev.luminyra.parley.Tone
import dev.luminyra.parley.ToneMeter
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import io.ktor.client.engine.okhttp.OkHttp
import java.net.HttpURLConnection
import java.net.URL
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Rule
import org.junit.Test

/**
 * 真实界面、真实 AudioRecord/AudioTrack 和 WebRTC；录到的内容换成合成音，播放前量一遍。
 * 主持人一侧和会控在 core 的 InteropTest 里，两边靠状态对上。
 */
class DeviceTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Test fun call() {
        val url = InstrumentationRegistry.getArguments().getString("tickets").orEmpty()
        assumeTrue("由 test/interop.sh android 启动", url.isNotEmpty())
        val app = InstrumentationRegistry.getInstrumentation().targetContext.applicationContext
        val audio = checkNotNull(app.getSystemService(AudioManager::class.java))
        val http = parleyHttp(OkHttp.create())
        val signals = CuttableSignals(WebSocketSignals(http))
        val tickets = HttpTicketSource(http, url)
        val tone = Tone(880)
        val meter = ToneMeter(440, listOf(880))
        val peers = WebRtcPeers(app, emptyList()) {
            setAudioBufferCallback { buffer, _, _, rate, _, time ->
                tone.fill(buffer, rate)
                time
            }
            setPlaybackSamplesReadyCallback { meter.add(it.data, it.sampleRate, it.channelCount) }
        }
        fun show() = rule.activityRule.scenario.onActivity {
            it.setContent { VoiceMeeting("test", "互通测试", tickets, signals, {}, peers) }
        }
        fun shows(text: String) = rule.onAllNodes(hasText(text)).fetchSemanticsNodes().isNotEmpty()
        fun recording() = audio.activeRecordingConfigurations.size
        fun until(what: String, check: () -> Boolean) = try {
            rule.waitUntil(what, 30_000) { check() }
        } catch (e: ComposeTimeoutException) {
            val texts = rule.onAllNodes(hasText("", substring = true)).fetchSemanticsNodes()
                .flatMap { it.config[SemanticsProperties.Text] }
            throw AssertionError("$what：录音 ${recording()} 路，界面 $texts", e)
        }
        fun hear(what: String) {
            val before = meter.hits
            until(what) { meter.hits >= before + 50 }
        }

        /** 告诉主持人一侧做到哪了。 */
        fun report(step: String) {
            val connection = URL(url.replace("/guest", "/step/$step")).openConnection() as HttpURLConnection
            assertEquals(204, connection.responseCode)
            connection.disconnect()
        }

        report("started")
        show()
        until("大厅") { rule.onAllNodes(hasTestTag("join")).fetchSemanticsNodes().isNotEmpty() }
        report("lobby")
        assertEquals("加入前不能采集", 0, recording())
        rule.onNodeWithTag("join-muted").performClick()
        until("连上") { shows("已连接") }
        report("connected")
        hear("静音加入也能听")
        assertEquals("静音加入不能采集", 0, recording())
        report("listening")
        Thread.sleep(1500)
        rule.onNodeWithTag("microphone").performClick()
        until("开麦后采集") { recording() == 1 }
        assertEquals(AudioManager.MODE_IN_COMMUNICATION, audio.mode)
        hear("听到主持人的 440 Hz")

        rule.activityRule.scenario.recreate()
        show()
        until("转屏后还在通话") { shows("已连接") }
        assertEquals(1, signals.opened)
        assertEquals(1, recording())
        report("ready")

        until("被禁麦并释放录音设备") { shows("主持人已禁麦") && recording() == 0 }
        hear("禁麦后仍能听")
        report("muted")
        until("解禁") { shows("麦克风已关闭") }
        Thread.sleep(1000)
        assertEquals("解禁后不能自动采集", 0, recording())
        report("unmuted")
        rule.onNodeWithTag("microphone").performClick()
        until("本人开麦") { recording() == 1 }
        Thread.sleep(4000)

        signals.cut()
        until("换票重连") { signals.opened == 2 && shows("已连接") && recording() == 1 }
        hear("重连后听到")
        report("reconnected")
        until("被移出") { shows("你已被移出会议") }
        until("释放录音设备并还原音频模式") { recording() == 0 && audio.mode == AudioManager.MODE_NORMAL }
        assertEquals("听到了自己", 0, meter.wrong)
        http.close()
    }
}
