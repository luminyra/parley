package dev.luminyra.parley

import io.ktor.client.HttpClient
import io.ktor.client.request.bearerAuth
import io.ktor.client.request.post
import io.ktor.client.statement.bodyAsText
import io.ktor.http.HttpStatusCode
import io.ktor.http.Url

const val MEETING_PROTOCOL = "parley-rtc.v2"

/** 受管多人会议的一次性票。不要缓存，也不要写日志。 */
class MeetingTicket(protocol: String, val url: String, val token: String) {
    init {
        require(protocol == MEETING_PROTOCOL && token.isNotBlank()) { "不是原生多人会议票" }
        require(isSafe(url, "wss", "ws") && '?' !in url && '#' !in url) { "信令地址无效" }
        val parsed = Url(url)
        require(parsed.user == null && parsed.password == null) { "信令地址不能携带凭证" }
    }

    override fun toString() = "MeetingTicket(***)"
}

class MeetingTicketDenied(val end: End) : Exception("无法加入会议（$end）")

/** 只请求已登录的业务后端。凭证在每次取票时读取，不能传 Parley 应用密钥。 */
class HttpMeetingTicketSource(
    private val http: HttpClient,
    private val url: String,
    private val credential: suspend () -> String,
) {
    init { require(isSafe(url, "https", "http")) { "领票地址须为 HTTPS（本机可用 HTTP）" } }

    suspend fun fetch(): MeetingTicket {
        val bearer = credential()
        require(bearer.isNotBlank() && !bearer.startsWith("parley_sk_")) { "必须使用业务登录凭证" }
        val response = http.post(url) { bearerAuth(bearer) }
        when (response.status) {
            HttpStatusCode.OK -> Unit
            HttpStatusCode.Unauthorized -> throw MeetingTicketDenied(End.Unauthorized)
            HttpStatusCode.Forbidden -> throw MeetingTicketDenied(End.Removed)
            HttpStatusCode.NotFound, HttpStatusCode.Gone -> throw MeetingTicketDenied(End.Ended)
            else -> error("领票失败：HTTP " + response.status.value)
        }
        val body = json.decodeFromString<TicketBody>(response.bodyAsText())
        return MeetingTicket(body.protocol.orEmpty(), body.url, body.token)
    }
}
