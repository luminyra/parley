package dev.luminyra.parley

import io.ktor.client.HttpClient
import io.ktor.client.request.bearerAuth
import io.ktor.client.request.post
import io.ktor.client.statement.bodyAsText
import io.ktor.http.HttpStatusCode
import io.ktor.http.Url
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json

const val PROTOCOL = "parley-rtc.v1"

/** 一次性入会票，最长 90 秒有效。不要保存或写日志。 */
class Ticket(val url: String, val token: String) {
    override fun toString() = "Ticket(***)"
}

sealed interface TicketAnswer {
    class Ready(val ticket: Ticket) : TicketAnswer

    /** 还没放行，或席位已收回。 */
    data object Waiting : TicketAnswer

    /** 权限正在切换，稍后再取。 */
    data object Syncing : TicketAnswer

    class Denied(val end: End) : TicketAnswer
}

/** 每次连接都要一张新票。抛异常表示暂时取不到，会退避后重试。 */
fun interface TicketSource {
    suspend fun fetch(): TicketAnswer
}

internal val json = Json { ignoreUnknownKeys = true }

/**
 * 从业务后端（或 Parley 的 `/v1/guest/ticket`）领票。
 *
 * [credential] 是访客 credential 或业务自己的登录令牌；应用密钥（`parley_sk_`）只能留在后端，传进来直接拒绝。
 */
class HttpTicketSource(
    private val http: HttpClient,
    private val url: String,
    private val credential: String? = null,
) : TicketSource {
    init {
        require(isSafe(url, "https", "http")) { "领票地址须为 HTTPS（本机可用 HTTP）" }
        require(credential?.startsWith("parley_sk_") != true) { "应用密钥不能放进客户端" }
    }

    override suspend fun fetch(): TicketAnswer {
        val response = http.post(url) { credential?.let { bearerAuth(it) } }
        return when (response.status) {
            HttpStatusCode.Unauthorized -> TicketAnswer.Denied(End.Unauthorized)
            HttpStatusCode.Forbidden -> TicketAnswer.Denied(End.Removed)
            HttpStatusCode.NotFound, HttpStatusCode.Gone -> TicketAnswer.Denied(End.Ended)
            HttpStatusCode.OK -> parse(response.bodyAsText())
            else -> error("领票失败：HTTP ${response.status.value}")
        }
    }

    private fun parse(text: String): TicketAnswer {
        val body = json.decodeFromString<TicketBody>(text)
        if (body.state == "waiting") return TicketAnswer.Waiting
        if (body.state == "syncing") return TicketAnswer.Syncing
        check(body.protocol == PROTOCOL && body.token.isNotEmpty() && isSafe(body.url, "wss", "ws")) { "不是原生语音票" }
        return TicketAnswer.Ready(Ticket(body.url, body.token))
    }
}

@Serializable
internal class TicketBody(
    val state: String? = null,
    val protocol: String? = null,
    val url: String = "",
    val token: String = "",
)

/** 明文只允许连本机（调试时 adb reverse 转发）。 */
internal fun isSafe(url: String, secure: String, plain: String): Boolean {
    if ("://" !in url) return false // Url("") 会当成 http://localhost。
    val parsed = runCatching { Url(url) }.getOrNull() ?: return false
    return when (parsed.protocol.name) {
        secure -> parsed.host.isNotEmpty()
        plain -> parsed.host in setOf("localhost", "127.0.0.1", "::1", "[::1]")
        else -> false
    }
}
