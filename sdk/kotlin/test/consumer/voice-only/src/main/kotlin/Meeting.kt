package consumer.voice

import android.content.Context
import androidx.compose.runtime.Composable
import dev.luminyra.parley.PeerFactory
import dev.luminyra.parley.TicketSource
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.voice.VoiceMeeting
import dev.luminyra.parley.voice.WebRtcPeers
import io.ktor.client.HttpClient
import org.webrtc.PeerConnection

fun peers(context: Context): PeerFactory =
    WebRtcPeers(context, listOf(PeerConnection.IceServer.builder("turn:turn.example:3478").createIceServer()))

@Composable
fun Meeting(id: String, tickets: TicketSource, http: HttpClient, close: () -> Unit) {
    VoiceMeeting(id, "周会", tickets, WebSocketSignals(http), close)
}
