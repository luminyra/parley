package dev.luminyra.parley.voice

import android.Manifest.permission.RECORD_AUDIO
import android.app.Application
import android.content.Context
import android.media.AudioDeviceInfo
import android.media.AudioManager
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.v2.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.lifecycle.Lifecycle
import dev.luminyra.parley.CallState
import dev.luminyra.parley.End
import dev.luminyra.parley.PeerEvent
import dev.luminyra.parley.Phase
import dev.luminyra.parley.SignalLink
import dev.luminyra.parley.Ticket
import dev.luminyra.parley.TicketAnswer
import dev.luminyra.parley.VoiceCall
import dev.luminyra.parley.VoicePeer
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf

private class FakePeer : VoicePeer {
    override val events = Channel<PeerEvent>(Channel.UNLIMITED)
    var microphone = false
    var closed = false
    override suspend fun offer() = "offer"
    override suspend fun accept(answer: String) { events.send(PeerEvent.Connected) }
    override suspend fun microphone(on: Boolean) { microphone = on }
    override suspend fun hearing() = false
    override suspend fun close() { closed = true; microphone = false }
}

private class FakeRoutes : AudioRoutes {
    override val state = MutableStateFlow(RouteState())
    var opened = 0
    var closed = 0
    var interrupt: () -> Unit = {}
    override fun open(onInterrupted: () -> Unit) { opened++; interrupt = onInterrupted }
    override fun select(route: Route) = Unit
    override fun close() { closed++ }
}

@RunWith(RobolectricTestRunner::class)
class MeetingTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val peers = mutableListOf<FakePeer>()
    private val incoming = Channel<String>(Channel.UNLIMITED)
    private val routes = FakeRoutes()
    private val model = MeetingModel(routes).apply {
        newCall = { microphone ->
            VoiceCall(
                { TicketAnswer.Ready(Ticket("wss://rtc.test/rtc/v1", "t")) },
                { FakePeer().also { peers += it } },
                { _, use ->
                    object : SignalLink {
                        override suspend fun send(text: String) { incoming.send(ANSWER) }
                        override suspend fun receive() = incoming.receiveCatching().getOrNull()
                    }.use()
                },
                microphone,
            )
        }
    }
    private var shown by mutableStateOf(true)
    private var closes = 0

    private fun show(granted: Boolean = true) {
        if (granted) shadowOf(RuntimeEnvironment.getApplication() as Application).grantPermissions(RECORD_AUDIO)
        rule.setContent { if (shown) MeetingHost(model, "周会") { closes++ } }
    }

    private fun waitFor(what: () -> Boolean) = rule.waitUntil(5000) { what() }
    private fun phase() = model.call?.state?.value?.phase
    private fun joinOpen() {
        rule.onNodeWithTag("join").performClick()
        waitFor { phase() == Phase.Connected && peers.last().microphone }
    }

    @Test fun `进入页面不领票也不采集`() {
        show()
        rule.onNodeWithTag("status").assertTextEquals("加入后才会使用麦克风")
        assertNull(model.call)
        assertEquals(0, routes.opened)
    }

    @Test fun `加入_关麦_离开`() {
        show()
        joinOpen()
        rule.onNodeWithTag("status").assertTextEquals("已连接")
        rule.onNodeWithTag("microphone").performClick()
        waitFor { !peers.single().microphone }
        rule.onNodeWithTag("leave").performClick()
        waitFor { peers.single().closed && routes.closed == 1 }
        assertEquals(1, closes)
    }

    @Test fun `禁麦时按钮不可用_解禁后本人再开`() {
        show()
        joinOpen()
        incoming.trySend("""{"type":"permissions","microphone":false}""")
        waitFor { !peers.single().microphone }
        rule.onNodeWithTag("microphone").assertIsNotEnabled()
        rule.onNodeWithText("主持人已禁麦").assertExists()
        incoming.trySend("""{"type":"permissions","microphone":true}""")
        waitFor { model.call?.state?.value?.allowed == true }
        assertFalse(peers.single().microphone)
        rule.onNodeWithTag("microphone").performClick()
        waitFor { peers.single().microphone }
    }

    @Test fun `退到后台断开并说明`() {
        show()
        joinOpen()
        rule.activityRule.scenario.moveToState(Lifecycle.State.CREATED)
        waitFor { peers.single().closed && routes.closed == 1 }
        rule.activityRule.scenario.moveToState(Lifecycle.State.RESUMED)
        rule.onNodeWithTag("status").assertTextEquals("应用退到后台，通话已断开")
        joinOpen()
        assertEquals(2, peers.size)
    }

    @Test fun `页面移除即断开`() {
        show()
        joinOpen()
        shown = false
        waitFor { peers.single().closed }
    }

    @Test fun `被电话打断时关麦_不自动恢复`() {
        show()
        joinOpen()
        rule.runOnUiThread { routes.interrupt() }
        waitFor { !peers.single().microphone }
        assertEquals(Phase.Connected, phase())
    }

    @Test fun `没授权时点静音加入不申请权限`() {
        show(granted = false)
        rule.onNodeWithTag("join-muted").performClick()
        waitFor { phase() == Phase.Connected }
        assertFalse(peers.single().microphone)
        assertNull(shadowOf(rule.activity).lastRequestedPermission)
    }

    @Test fun `点开麦加入才申请权限`() {
        show(granted = false)
        rule.onNodeWithTag("join").performClick()
        rule.waitForIdle()
        assertEquals(listOf(RECORD_AUDIO), shadowOf(rule.activity).lastRequestedPermission.requestedPermissions.toList())
        assertNull(model.call)
    }

    private companion object {
        const val ANSWER = """{"type":"answer","sdp":"answer","microphone":true}"""
    }
}

@RunWith(RobolectricTestRunner::class)
class ScreenTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Test fun `终态只有断网和席位收回能重新加入`() {
        var state by mutableStateOf(CallState())
        rule.setContent { MeetingScreen("周会", state, RouteState(), false, {}, {}, {}, {}) }
        for (end in End.entries) {
            state = CallState(Phase.Finished, end)
            rule.waitForIdle()
            val rejoin = rule.onNodeWithTag("rejoin")
            if (end == End.Disconnected || end == End.Waiting) rejoin.assertExists() else rejoin.assertDoesNotExist()
            rule.onNodeWithTag("microphone").assertDoesNotExist()
        }
    }
}

@RunWith(RobolectricTestRunner::class)
class RoutesTest {
    @Test fun `按蓝牙_耳机_听筒_扬声器的顺序选_本人选的优先`() {
        val all = Route.entries
        assertEquals(Route.Bluetooth, pickRoute(all, null))
        assertEquals(Route.Speaker, pickRoute(all, Route.Speaker))
        assertEquals(Route.Earpiece, pickRoute(listOf(Route.Speaker, Route.Earpiece), Route.Bluetooth))
        assertNull(pickRoute(emptyList(), null))
        assertEquals(Route.Wired, routeOf(AudioDeviceInfo.TYPE_USB_HEADSET))
        assertNull(routeOf(AudioDeviceInfo.TYPE_HDMI))
    }

    @Test fun `打开时进入通话模式_关闭后还原`() {
        val app = RuntimeEnvironment.getApplication()
        val audio = app.getSystemService(Context.AUDIO_SERVICE) as AudioManager
        val routes = SystemAudioRoutes(app)
        var interrupted = false
        routes.open { interrupted = true }
        assertEquals(AudioManager.MODE_IN_COMMUNICATION, audio.mode)
        val request = shadowOf(audio).lastAudioFocusRequest
        request.listener.onAudioFocusChange(AudioManager.AUDIOFOCUS_LOSS_TRANSIENT)
        assertTrue(interrupted)
        routes.close()
        assertEquals(AudioManager.MODE_NORMAL, audio.mode)
        assertEquals(request.audioFocusRequest, shadowOf(audio).lastAbandonedAudioFocusRequest)
        assertEquals(RouteState(), routes.state.value)
    }
}
