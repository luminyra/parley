package consumer.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import dev.luminyra.parley.HttpTicketSource
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import dev.luminyra.parley.voice.VoiceMeeting
import io.ktor.client.engine.okhttp.OkHttp

class MainActivity : ComponentActivity() {
    private val http = parleyHttp(OkHttp.create())

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val tickets = HttpTicketSource(http, "https://app.example/session/rtc-ticket", "login-token")
        setContent { VoiceMeeting("demo", "周会", tickets, WebSocketSignals(http), ::finish) }
    }

    override fun onDestroy() {
        http.close()
        super.onDestroy()
    }
}
