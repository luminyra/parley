package dev.luminyra.parley

import io.ktor.client.HttpClient
import io.ktor.client.engine.HttpClientEngine
import io.ktor.client.plugins.websocket.WebSockets
import io.ktor.client.plugins.websocket.webSocket
import io.ktor.websocket.Frame
import io.ktor.websocket.readText
import kotlinx.serialization.Serializable

/** 一条信令连接。[receive] 返回 null 表示已断开。 */
interface SignalLink {
    suspend fun send(text: String)
    suspend fun receive(): String?
}

fun interface Signals {
    suspend fun open(url: String, use: suspend SignalLink.() -> Unit)
}

/**
 * 领票和信令共用的客户端。
 *
 * 不开 WebSocket 的 ping：断线由媒体连接的状态发现，而且较早的节点在应答一秒后收到 ping 会断开通话。
 */
fun parleyHttp(engine: HttpClientEngine) = HttpClient(engine) {
    install(WebSockets)
    followRedirects = false
    expectSuccess = false
}

class WebSocketSignals(private val http: HttpClient) : Signals {
    override suspend fun open(url: String, use: suspend SignalLink.() -> Unit) = http.webSocket(url) {
        val session = this
        object : SignalLink {
            override suspend fun send(text: String) = session.send(Frame.Text(text))
            override suspend fun receive(): String? {
                val frame = incoming.receiveCatching().getOrNull() ?: return null
                return (frame as? Frame.Text ?: error("信令只有文本")).readText()
            }
        }.use()
    }
}

@Serializable
internal class SignalMessage(
    val type: String,
    val token: String? = null,
    val sdp: String? = null,
    val microphone: Boolean? = null,
    val reason: String? = null,
)
