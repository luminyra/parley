package dev.luminyra.parley

import com.sun.net.httpserver.HttpServer
import io.ktor.client.engine.okhttp.OkHttp
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.seconds
import kotlin.time.TimeSource
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.withTimeoutOrNull
import org.junit.Assume.assumeTrue

/** 代替业务后端：只有它拿着应用密钥，客户端只见到领票地址。 */
private class Backend(private val api: String, private val key: String) : AutoCloseable {
    private val http = HttpClient.newHttpClient()
    private val session = field(post("/v1/backend/meetings", """{"ownerId":"host","requestId":"${UUID.randomUUID()}","title":"interop"}"""), "sessionId")
    private val base = "/v1/backend/sessions/$session"
    private val invited = post("$base/invitations")
    private val guest = "$base/guests/${field(invited, "guestId")}"
    private val credential = field(post("/v1/guest/redeem", """{"displayName":"Guest"}""", field(invited, "invitation")), "credential")
    val guestTickets = AtomicInteger()

    /** 安卓端报来的进度，两边按它对步。 */
    val steps: MutableSet<String> = ConcurrentHashMap.newKeySet()
    private val server = HttpServer.create(InetSocketAddress(InetAddress.getLoopbackAddress(), 0), 0).apply {
        fun ticket(path: String, target: String, bearer: String, count: AtomicInteger?) = createContext(path) { exchange ->
            count?.incrementAndGet()
            val answer = send(target, "", bearer)
            val body = answer.body().toByteArray()
            exchange.sendResponseHeaders(answer.statusCode(), body.size.toLong())
            exchange.responseBody.use { it.write(body) }
        }
        ticket("/host", "$base/host-ticket", key, null)
        ticket("/guest", "/v1/guest/ticket", credential, guestTickets)
        createContext("/step/") { exchange ->
            steps += exchange.requestURI.path.substringAfterLast('/')
            exchange.sendResponseHeaders(204, -1)
            exchange.close()
        }
        start()
    }
    val port = server.address.port

    fun admit() = post("$guest/admit")
    fun mute() = post("$guest/mute")
    fun unmute() = post("$guest/unmute")
    fun muteAll(muted: Boolean) = post("$base/microphone-policy", """{"muted":$muted}""")
    fun remove() = post("$guest/remove")
    fun end() = post("$base/end")

    private fun send(path: String, body: String, bearer: String) = http.send(
        HttpRequest.newBuilder(URI(api + path)).header("Authorization", "Bearer $bearer")
            .POST(HttpRequest.BodyPublishers.ofString(body)).build(),
        HttpResponse.BodyHandlers.ofString(),
    )

    private fun post(path: String, body: String = "", bearer: String = key): String {
        val answer = send(path, body, bearer)
        check(answer.statusCode() == 200) { "$path: ${answer.statusCode()}" }
        return answer.body()
    }

    private fun field(body: String, name: String) = Regex("\"$name\":\"([^\"]+)\"").find(body)!!.groupValues[1]

    override fun close() = server.stop(0)
}

private class Client(scope: CoroutineScope, backend: Backend, role: String, hz: Int, other: Int) {
    val meter = ToneMeter(other, listOf(hz))
    private val http = parleyHttp(OkHttp.create())
    val signals = CuttableSignals(WebSocketSignals(http))
    val call = VoiceCall(
        HttpTicketSource(http, "http://127.0.0.1:${backend.port}/$role"), { JvmPeer(hz, meter) }, signals, microphone = true,
    )
    val result: Deferred<End> = scope.async(Dispatchers.Default) { http.use { call.run() } }
    val state get() = call.state.value
}

private suspend fun until(what: String, seconds: Int = 20, check: () -> Boolean) {
    val start = TimeSource.Monotonic.markNow()
    while (!check()) {
        check(start.elapsedNow() < seconds.seconds) { "超时：$what" }
        delay(50)
    }
    println("  $what（${start.elapsedNow().inWholeMilliseconds} ms）")
}

private suspend fun ToneMeter.untilHeard(what: String) {
    val before = hits
    until(what) { hits >= before + 50 }
}

private suspend fun ToneMeter.assertSilent() {
    delay(700) // 抖动缓冲里剩的放完。
    val before = hits
    delay(1500)
    assertEquals(before, hits, "禁麦后仍收到声音")
}

/** 对着真的 Parley 和 parley-rtc 跑，由 test/interop.sh 启动；平时跳过。 */
class InteropTest {
    private fun live(test: suspend CoroutineScope.(Backend) -> Unit) {
        val api = System.getenv("PARLEY_TEST_API")
        assumeTrue("由 test/interop.sh 启动", api != null)
        Backend(api, System.getenv("PARLEY_TEST_KEY")).use { backend ->
            runBlocking { withTimeout(150.seconds) { test(backend) } }
        }
    }

    @Test fun `两个 JVM 端互通`() = live { backend ->
        val host = Client(this, backend, "host", 440, 880)
        val guest = Client(this, backend, "guest", 880, 440)
        until("访客等候") { guest.state.phase == Phase.Waiting }
        backend.admit()
        until("双方连上") { host.state.phase == Phase.Connected && guest.state.phase == Phase.Connected }
        host.meter.untilHeard("主持人解码出访客的 880 Hz")
        guest.meter.untilHeard("访客解码出主持人的 440 Hz")
        until("双方显示有声音") { host.state.hearing && guest.state.hearing }

        backend.mute()
        until("访客被禁麦") { !guest.state.allowed && !guest.state.microphone }
        assertFalse(guest.call.setMicrophone(true))
        host.meter.assertSilent()
        guest.meter.untilHeard("禁麦后仍能听")
        until("主持人显示没有声音") { !host.state.hearing }

        guest.signals.cut()
        until("访客换票重连") { guest.signals.opened == 2 && guest.state.phase == Phase.Connected }
        assertFalse(guest.state.allowed)
        assertEquals(1, host.signals.opened)

        backend.muteAll(true)
        backend.unmute()
        delay(2000)
        assertFalse(guest.state.allowed, "全场禁麦仍应生效")
        backend.muteAll(false)
        until("解禁") { guest.state.allowed }
        assertFalse(guest.state.microphone)
        host.meter.assertSilent()
        assertTrue(guest.call.setMicrophone(true))
        host.meter.untilHeard("本人开麦后又听到")

        val second = Client(this, backend, "guest", 880, 440)
        assertEquals(End.Replaced, guest.result.await())
        until("新设备连上") { second.state.phase == Phase.Connected }
        backend.remove()
        assertEquals(End.Removed, second.result.await())
        backend.end()
        assertEquals(End.Ended, host.result.await())
        assertEquals(0, host.meter.wrong + guest.meter.wrong, "听到了自己")
    }

    /** 访客是模拟器里的真实会议界面，见 voice 的 DeviceTest。 */
    @Test fun `安卓端互通`() = live { backend ->
        val serial = System.getenv("PARLEY_TEST_SERIAL")
        assumeTrue("加参数 android 才跑", serial != null)
        fun adb(vararg args: String) = ProcessBuilder(listOf(System.getenv("PARLEY_TEST_ADB"), "-s", serial) + args).redirectErrorStream(true)
        backend.admit()
        val host = Client(this, backend, "host", 440, 880)
        check(adb("reverse", "tcp:${backend.port}", "tcp:${backend.port}").start().waitFor() == 0)
        val device = async(Dispatchers.IO) {
            val process = adb(
                "shell", "am", "instrument", "-w", "-e", "class", "dev.luminyra.parley.voice.DeviceTest",
                "-e", "tickets", "http://127.0.0.1:${backend.port}/guest",
                "dev.luminyra.parley.voice.test/androidx.test.runner.AndroidJUnitRunner",
            ).start()
            process.inputStream.bufferedReader().readText()
        }
        suspend fun step(action: suspend () -> Unit) {
            try {
                action()
            } catch (e: IllegalStateException) {
                // 设备上的失败原因更有用，等它自己超时。
                throw AssertionError("${e.message}，已到 ${backend.steps}\n${withTimeoutOrNull(40.seconds) { device.await() }}", e)
            }
        }
        step {
            until("主持人连上") { host.state.phase == Phase.Connected }
            until("安卓进入大厅", 60) { "lobby" in backend.steps || device.isCompleted }
            if (device.isCompleted) throw AssertionError(device.await())
            until("安卓静音加入并听到主持人", 40) { "listening" in backend.steps }
            delay(1000)
            assertEquals(0, host.meter.hits, "静音加入却发出了声音")
            until("主持人解码出安卓的 880 Hz", 40) { host.meter.hits >= 50 }
            System.getenv("PARLEY_TEST_SHOT")?.let { adb("exec-out", "screencap", "-p").redirectOutput(java.io.File(it)).start().waitFor() }
            until("安卓听到主持人，转屏后仍在通话", 40) { "ready" in backend.steps }
            assertEquals(1, backend.guestTickets.get(), "转屏不该重连")
            backend.mute()
            until("安卓被禁麦并释放录音设备", 40) { "muted" in backend.steps }
            host.meter.assertSilent()
            backend.unmute()
            until("安卓解禁后没有自动采集", 40) { "unmuted" in backend.steps }
            host.meter.untilHeard("安卓本人开麦后又听到")
            until("安卓换票重连并听到主持人", 60) { "reconnected" in backend.steps }
            assertEquals(2, backend.guestTickets.get())
            host.meter.untilHeard("重连后又听到安卓")
            backend.remove()
        }
        val output = device.await()
        println(output)
        assertTrue("OK (1 test)" in output, output)
        backend.end()
        assertEquals(End.Ended, host.result.await())
        assertEquals(0, host.meter.wrong, "听到了自己")
    }
}
