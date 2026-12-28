package dev.luminyra.parley

import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.seconds
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.testTimeSource

private class FakePeer(val stuck: Boolean = false) : VoicePeer {
    override val events = Channel<PeerEvent>(Channel.UNLIMITED)
    val microphones = mutableListOf<Boolean>()
    var accepted: String? = null
    var closed = 0

    override suspend fun offer(): String {
        if (stuck) awaitCancellation()
        return "offer-sdp"
    }
    override suspend fun accept(answer: String) { accepted = answer }
    override suspend fun microphone(on: Boolean) { microphones += on }
    override suspend fun hearing() = true
    override suspend fun close() { closed++ }
}

private class FakeLink : SignalLink {
    val sent = mutableListOf<String>()
    val incoming = Channel<String>(Channel.UNLIMITED)
    override suspend fun send(text: String) { sent += text }
    override suspend fun receive() = incoming.receiveCatching().getOrNull()
}

@OptIn(ExperimentalCoroutinesApi::class)
private class Stage(val scope: TestScope, microphone: Boolean = true, val stuck: Boolean = false) {
    val peers = mutableListOf<FakePeer>()
    val links = mutableListOf<FakeLink>()
    var issued = 0
    var answer: suspend () -> TicketAnswer = { TicketAnswer.Ready(Ticket("wss://rtc.test/rtc/v1", "t${++issued}")) }
    val call = VoiceCall(
        { answer() },
        { FakePeer(stuck).also { peers += it } },
        { _, use -> FakeLink().also { links += it }.use() },
        microphone, scope.testTimeSource,
    )
    val result = scope.backgroundScope.async { call.run() }
    val state get() = call.state.value

    fun say(text: String) {
        links.last().incoming.trySend(text)
        scope.runCurrent()
    }
    fun media(event: PeerEvent) {
        peers.last().events.trySend(event)
        scope.runCurrent()
    }
    fun connect(allowed: Boolean = true) {
        scope.runCurrent()
        say("""{"type":"answer","sdp":"answer-sdp","microphone":$allowed}""")
        media(PeerEvent.Connected)
        assertEquals(Phase.Connected, state.phase)
    }
}

@OptIn(ExperimentalCoroutinesApi::class)
class VoiceCallTest {
    @Test fun `连上以后才采集`() = runTest {
        val stage = Stage(this)
        runCurrent()
        assertEquals(Phase.Connecting, stage.state.phase)
        assertEquals(listOf("""{"type":"offer","token":"t1","sdp":"offer-sdp"}"""), stage.links.single().sent)
        stage.say("""{"type":"answer","sdp":"answer-sdp","microphone":true}""")
        assertEquals("answer-sdp", stage.peers.single().accepted)
        assertEquals(emptyList(), stage.peers.single().microphones)
        stage.media(PeerEvent.Connected)
        assertEquals(listOf(true), stage.peers.single().microphones)
        advanceTimeBy(1.seconds)
        assertTrue(stage.state.hearing)
    }

    @Test fun `静音加入不采集`() = runTest {
        val stage = Stage(this, microphone = false)
        stage.connect()
        assertEquals(emptyList(), stage.peers.single().microphones)
        assertTrue(stage.call.setMicrophone(true))
        runCurrent()
        assertEquals(listOf(true), stage.peers.single().microphones)
    }

    @Test fun `禁麦停止采集_解禁后要本人再开`() = runTest {
        val stage = Stage(this)
        stage.connect()
        stage.say("""{"type":"permissions","microphone":false}""")
        assertEquals(listOf(true, false), stage.peers.single().microphones)
        assertFalse(stage.call.setMicrophone(true))
        stage.say("""{"type":"permissions","microphone":true}""")
        assertTrue(stage.state.allowed)
        assertFalse(stage.state.microphone)
        assertEquals(listOf(true, false), stage.peers.single().microphones)
        assertTrue(stage.call.setMicrophone(true))
        runCurrent()
        assertEquals(listOf(true, false, true), stage.peers.single().microphones)
    }

    @Test fun `入会时已被禁麦就不采集`() = runTest {
        val stage = Stage(this)
        stage.connect(allowed = false)
        assertEquals(emptyList(), stage.peers.single().microphones)
        assertFalse(stage.state.microphone)
    }

    @Test fun `移出_结束_替换不重连`() = runTest {
        for ((reason, end) in listOf("removed" to End.Removed, "ended" to End.Ended, "replaced" to End.Replaced)) {
            val stage = Stage(this)
            stage.connect()
            stage.say("""{"type":"leave","reason":"$reason"}""")
            assertEquals(end, stage.result.await())
            assertEquals(CallState(Phase.Finished, end), stage.state)
            assertEquals(1, stage.issued)
            assertEquals(1, stage.peers.single().closed)
            assertFalse(stage.call.setMicrophone(true))
        }
    }

    @Test fun `终止通知先于断线到达时以通知为准`() = runTest {
        val stage = Stage(this)
        runCurrent()
        stage.links.last().incoming.trySend("""{"type":"leave","reason":"removed"}""")
        stage.links.last().incoming.close()
        assertEquals(End.Removed, stage.result.await())
    }

    @Test fun `断线换新票重连_保留开麦`() = runTest {
        val stage = Stage(this)
        stage.connect()
        stage.links.last().incoming.close()
        runCurrent()
        assertEquals(Phase.Reconnecting, stage.state.phase)
        assertEquals(1, stage.peers[0].closed)
        advanceTimeBy(1.seconds)
        assertEquals(2, stage.issued)
        assertTrue(stage.links[1].sent.single().contains("\"t2\""))
        stage.connect()
        assertEquals(listOf(true), stage.peers[1].microphones)
    }

    @Test fun `短暂断连能恢复_超过三秒换连接`() = runTest {
        val stage = Stage(this)
        stage.connect()
        stage.media(PeerEvent.Disconnected)
        advanceTimeBy(2.seconds)
        stage.media(PeerEvent.Connected)
        advanceTimeBy(5.seconds)
        assertEquals(1, stage.issued)
        stage.media(PeerEvent.Disconnected)
        advanceTimeBy(4.seconds)
        assertEquals(2, stage.issued)
    }

    @Test fun `一直连不上_有限次后放弃`() = runTest {
        val stage = Stage(this)
        stage.answer = { stage.issued++; error("503") }
        assertEquals(End.Disconnected, stage.result.await())
        assertEquals(7, stage.issued)
    }

    @Test fun `协商卡住_二十秒超时并释放`() = runTest {
        val stage = Stage(this, stuck = true)
        advanceTimeBy(21.seconds)
        assertEquals(1, stage.peers[0].closed)
        assertTrue(stage.issued >= 2)
    }

    @Test fun `等候放行后入会_通话中席位收回则结束`() = runTest {
        val stage = Stage(this)
        val ready = stage.answer
        stage.answer = { TicketAnswer.Waiting }
        runCurrent()
        assertEquals(Phase.Waiting, stage.state.phase)
        advanceTimeBy(60.seconds)
        assertEquals(Phase.Waiting, stage.state.phase)
        stage.answer = ready
        advanceTimeBy(6.seconds)
        stage.connect()
        stage.answer = { TicketAnswer.Waiting }
        stage.links.last().incoming.close()
        assertEquals(End.Waiting, stage.result.await())
    }

    @Test fun `重连时后端拒绝就结束`() = runTest {
        val stage = Stage(this)
        stage.connect()
        stage.answer = { TicketAnswer.Denied(End.Removed) }
        stage.links.last().incoming.close()
        assertEquals(End.Removed, stage.result.await())
    }

    @Test fun `主动离开会释放媒体`() = runTest {
        val stage = Stage(this)
        val call = stage.call
        stage.connect()
        stage.result.cancelAndJoin()
        assertEquals(1, stage.peers.single().closed)
        assertEquals(CallState(Phase.Finished, End.Closed), call.state.value)
    }

    @Test fun `麦克风打不开仍能听_再开时换新连接`() = runTest {
        val stage = Stage(this)
        stage.connect()
        stage.media(PeerEvent.MicrophoneFailed)
        assertTrue(stage.state.microphoneFailed)
        assertFalse(stage.state.microphone)
        assertEquals(Phase.Connected, stage.state.phase)
        assertTrue(stage.call.setMicrophone(true))
        assertFalse(stage.state.microphoneFailed)
        advanceTimeBy(1.seconds)
        assertEquals(1, stage.peers[0].closed)
        stage.connect()
        assertEquals(listOf(true), stage.peers[1].microphones)
    }

    @Test fun `领票卡住会超时重试`() = runTest {
        val stage = Stage(this)
        val ready = stage.answer
        val asked = CompletableDeferred<Unit>()
        stage.answer = { asked.complete(Unit); awaitCancellation() }
        launch { asked.await(); stage.answer = ready }
        advanceTimeBy(8.seconds)
        assertEquals(1, stage.issued)
    }
}
