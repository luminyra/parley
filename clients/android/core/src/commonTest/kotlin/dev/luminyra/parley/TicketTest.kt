package dev.luminyra.parley

import io.ktor.client.HttpClient
import io.ktor.client.engine.mock.MockEngine
import io.ktor.client.engine.mock.respond
import io.ktor.http.HttpMethod
import io.ktor.http.HttpStatusCode
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertIs
import kotlinx.coroutines.test.runTest

private const val URL = "https://app.test/session/rtc-ticket"

private fun source(body: String, status: Int = 200) = HttpTicketSource(
    HttpClient(MockEngine {
        assertEquals(HttpMethod.Post, it.method)
        assertEquals("Bearer parley_guest_x", it.headers["Authorization"])
        respond(body, HttpStatusCode.fromValue(status))
    }),
    URL, "parley_guest_x",
)

class TicketTest {
    @Test fun `取到票`() = runTest {
        val answer = source("""{"protocol":"parley-rtc.v1","url":"wss://r.test/rtc/v1","token":"secret","role":"guest"}""").fetch()
        val ticket = assertIs<TicketAnswer.Ready>(answer).ticket
        assertEquals("wss://r.test/rtc/v1", ticket.url)
        assertFalse("secret" in ticket.toString())
    }

    @Test fun `等候和同步中`() = runTest {
        assertEquals(TicketAnswer.Waiting, source("""{"state":"waiting"}""").fetch())
        assertEquals(TicketAnswer.Syncing, source("""{"state":"syncing"}""").fetch())
    }

    @Test fun `终态和可重试的状态码`() = runTest {
        for ((status, end) in listOf(401 to End.Unauthorized, 403 to End.Removed, 404 to End.Ended, 410 to End.Ended)) {
            assertEquals(end, assertIs<TicketAnswer.Denied>(source("{}", status).fetch()).end)
        }
        for (status in listOf(302, 429, 500, 503)) assertFailsWith<IllegalStateException> { source("{}", status).fetch() }
    }

    @Test fun `不接受别的协议和明文地址`() = runTest {
        for (body in listOf(
            """{"url":"wss://r.test","token":"x"}""",
            """{"protocol":"parley-rtc.v1","url":"ws://r.test/rtc/v1","token":"x"}""",
            """{"protocol":"parley-rtc.v1","url":"wss://r.test/rtc/v1"}""",
        )) assertFailsWith<IllegalStateException> { source(body).fetch() }
    }

    @Test fun `应用密钥和明文领票地址直接拒绝`() {
        val http = HttpClient(MockEngine { respond("") })
        assertFailsWith<IllegalArgumentException> { HttpTicketSource(http, URL, "parley_sk_x") }
        for (url in listOf("http://app.test/t", "ftp://app.test", "")) {
            assertFailsWith<IllegalArgumentException> { HttpTicketSource(http, url) }
        }
        HttpTicketSource(http, "http://127.0.0.1:8080/v1/guest/ticket")
    }
}
