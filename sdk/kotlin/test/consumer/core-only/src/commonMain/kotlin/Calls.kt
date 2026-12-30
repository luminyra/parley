package consumer

import dev.luminyra.parley.CallState
import dev.luminyra.parley.End
import dev.luminyra.parley.HttpTicketSource
import dev.luminyra.parley.PeerFactory
import dev.luminyra.parley.VoiceCall
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import io.ktor.client.HttpClient
import io.ktor.client.engine.HttpClientEngine
import kotlinx.coroutines.flow.StateFlow

class Calls(engine: HttpClientEngine, private val peers: PeerFactory) {
    private val http: HttpClient = parleyHttp(engine)

    fun prepare(url: String, credential: String) =
        VoiceCall(HttpTicketSource(http, url, credential), peers, WebSocketSignals(http), microphone = false)
}

fun watch(call: VoiceCall): StateFlow<CallState> = call.state

suspend fun join(call: VoiceCall): End = call.run()
