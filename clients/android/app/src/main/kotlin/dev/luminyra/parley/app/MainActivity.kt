package dev.luminyra.parley.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedSecureTextField
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewmodel.compose.viewModel
import dev.luminyra.parley.HttpTicketSource
import dev.luminyra.parley.TicketSource
import dev.luminyra.parley.WebSocketSignals
import dev.luminyra.parley.parleyHttp
import dev.luminyra.parley.voice.VoiceMeeting
import io.ktor.client.engine.okhttp.OkHttp

/** 凭证只在内存里，不进 SavedState 和日志。 */
class DemoModel : ViewModel() {
    private val http = parleyHttp(OkHttp.create())
    val signals = WebSocketSignals(http)
    var url by mutableStateOf("http://127.0.0.1:8080/v1/guest/ticket")
    val credential = TextFieldState()
    var invalid by mutableStateOf(false)
    var tickets by mutableStateOf<TicketSource?>(null)

    fun open() {
        tickets = try {
            HttpTicketSource(http, url.trim(), credential.text.trim().toString().ifEmpty { null })
        } catch (_: IllegalArgumentException) {
            null
        }
        invalid = tickets == null
    }

    override fun onCleared() = http.close()
}

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        setContent {
            MaterialTheme(if (isSystemInDarkTheme()) darkColorScheme() else lightColorScheme()) {
                val model = viewModel { DemoModel() }
                val tickets = model.tickets
                if (tickets == null) {
                    Entry(model)
                } else {
                    VoiceMeeting("demo", stringResource(R.string.demo_meeting), tickets, model.signals, { model.tickets = null })
                }
            }
        }
    }
}

@Composable
private fun Entry(model: DemoModel) {
    Surface(Modifier.fillMaxSize()) {
        Column(Modifier.safeDrawingPadding().padding(24.dp), Arrangement.spacedBy(12.dp)) {
            Text(stringResource(R.string.demo_meeting), style = MaterialTheme.typography.headlineSmall)
            OutlinedTextField(
                model.url, { model.url = it }, Modifier.fillMaxWidth(),
                label = { Text(stringResource(R.string.demo_url)) }, singleLine = true,
            )
            OutlinedSecureTextField(
                model.credential, Modifier.fillMaxWidth(),
                label = { Text(stringResource(R.string.demo_credential)) },
            )
            if (model.invalid) Text(stringResource(R.string.demo_invalid), color = MaterialTheme.colorScheme.error)
            Button(model::open, Modifier.fillMaxWidth()) { Text(stringResource(R.string.demo_next)) }
        }
    }
}
