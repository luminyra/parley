package dev.luminyra.parley.voice

import android.Manifest.permission.RECORD_AUDIO
import android.content.pm.PackageManager
import android.media.AudioManager
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts.RequestPermission
import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import dev.luminyra.parley.CallState
import dev.luminyra.parley.End
import dev.luminyra.parley.PeerFactory
import dev.luminyra.parley.Phase
import dev.luminyra.parley.Signals
import dev.luminyra.parley.TicketSource
import dev.luminyra.parley.VoiceCall

/**
 * 双人语音会议。进入时不申请权限、不领票，点了加入才开始；从界面移除即断开。
 *
 * [meeting] 区分不同会议，转屏前后要相同。[onClose] 只表示离开这个页面，归还业务席位由接入方另调 leave。
 */
@Composable
fun VoiceMeeting(
    meeting: String,
    title: String,
    tickets: TicketSource,
    signals: Signals,
    onClose: () -> Unit,
    peers: PeerFactory? = null,
) {
    val app = LocalContext.current.applicationContext
    val model = viewModel(key = "parley:$meeting") { MeetingModel(SystemAudioRoutes(app)) }
    SideEffect {
        model.newCall = { microphone -> VoiceCall(tickets, peers ?: WebRtcPeers(app), signals, microphone) }
    }
    MeetingHost(model, title, onClose)
}

@Composable
internal fun MeetingHost(model: MeetingModel, title: String, onClose: () -> Unit) {
    val context = LocalContext.current
    val activity = LocalActivity.current
    val call = model.call
    var denied by rememberSaveable { mutableStateOf(false) }
    val permission = rememberLauncherForActivityResult(RequestPermission()) { granted ->
        denied = !granted
        val current = model.call
        // 拒绝后仍能加入听；通话中申请的，同意了才开麦。
        if (current == null || current.state.value.phase == Phase.Finished) model.join(granted)
        else if (granted) current.setMicrophone(true)
    }
    fun withMicrophone(action: () -> Unit) {
        if (context.checkSelfPermission(RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) {
            denied = false
            action()
        } else {
            permission.launch(RECORD_AUDIO)
        }
    }
    val leave = {
        model.leave()
        onClose()
    }

    DisposableEffect(model) {
        onDispose { if (activity?.isChangingConfigurations != true) model.leave() }
    }
    LifecycleEventEffect(Lifecycle.Event.ON_STOP) {
        if (activity?.isChangingConfigurations != true) model.background()
    }

    if (call == null) {
        Lobby(title, model.backgrounded, { withMicrophone { model.join(true) } }, { model.join(false) }, leave)
        return
    }
    val state by call.state.collectAsStateWithLifecycle()
    val routes by model.routes.state.collectAsStateWithLifecycle()
    if (state.phase != Phase.Finished) InCall()
    MeetingScreen(
        title, state, routes, denied,
        onMicrophone = { on -> if (on) withMicrophone { call.setMicrophone(true) } else call.setMicrophone(false) },
        onRoute = model.routes::select,
        onRejoin = { withMicrophone { model.join(true) } },
        onLeave = leave,
    )
}

/** 通话中不熄屏（熄屏等于退到后台），音量键调通话音量。 */
@Composable
private fun InCall() {
    val view = LocalView.current
    val activity = LocalActivity.current
    DisposableEffect(view, activity) {
        val stream = activity?.volumeControlStream
        view.keepScreenOn = true
        activity?.volumeControlStream = AudioManager.STREAM_VOICE_CALL
        onDispose {
            view.keepScreenOn = false
            if (stream != null) activity.volumeControlStream = stream
        }
    }
}

@Composable
private fun Lobby(title: String, backgrounded: Boolean, join: () -> Unit, joinMuted: () -> Unit, close: () -> Unit) {
    Page(title, stringResource(if (backgrounded) R.string.parley_backgrounded else R.string.parley_lobby)) {
        Button(join, Modifier.fillMaxWidth().testTag("join")) { Text(stringResource(R.string.parley_join)) }
        OutlinedButton(joinMuted, Modifier.fillMaxWidth().testTag("join-muted")) {
            Text(stringResource(R.string.parley_join_muted))
        }
        TextButton(close, Modifier.fillMaxWidth().testTag("close")) { Text(stringResource(R.string.parley_close)) }
    }
}

/** 只画状态，不碰媒体。 */
@Composable
internal fun MeetingScreen(
    title: String,
    state: CallState,
    routes: RouteState,
    permissionDenied: Boolean,
    onMicrophone: (Boolean) -> Unit,
    onRoute: (Route) -> Unit,
    onRejoin: () -> Unit,
    onLeave: () -> Unit,
) {
    val finished = state.phase == Phase.Finished
    Page(title, stringResource(state.label())) {
        if (finished) {
            // 移出、结束、替换是终态，不给重新加入。
            if (state.end == End.Disconnected || state.end == End.Waiting) {
                Button(onRejoin, Modifier.fillMaxWidth().testTag("rejoin")) { Text(stringResource(R.string.parley_rejoin)) }
            }
            OutlinedButton(onLeave, Modifier.fillMaxWidth().testTag("close")) { Text(stringResource(R.string.parley_close)) }
            return@Page
        }
        if (state.phase == Phase.Connected) {
            Person(
                stringResource(R.string.parley_peer),
                stringResource(if (state.hearing) R.string.parley_peer_heard else R.string.parley_peer_quiet),
                state.hearing,
            )
        }
        Person(
            stringResource(R.string.parley_me),
            stringResource(
                when {
                    !state.allowed -> R.string.parley_me_muted
                    state.microphone -> R.string.parley_me_on
                    else -> R.string.parley_me_off
                },
            ),
            state.microphone,
        )
        val problem = when {
            state.microphoneFailed -> R.string.parley_mic_failed
            permissionDenied -> R.string.parley_permission
            else -> null
        }
        if (problem != null) Text(stringResource(problem), color = MaterialTheme.colorScheme.error)
        if (routes.available.size > 1) {
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                for (route in routes.available) {
                    FilterChip(
                        route == routes.selected, { onRoute(route) }, { Text(stringResource(route.label())) },
                        Modifier.testTag("route-${route.name}"),
                    )
                }
            }
        }
        Button({ onMicrophone(!state.microphone) }, Modifier.fillMaxWidth().testTag("microphone"), enabled = state.allowed) {
            Text(stringResource(if (state.microphone) R.string.parley_mic_close else R.string.parley_mic_open))
        }
        Button(
            onLeave, Modifier.fillMaxWidth().testTag("leave"),
            colors = ButtonDefaults.buttonColors(MaterialTheme.colorScheme.error, MaterialTheme.colorScheme.onError),
        ) { Text(stringResource(R.string.parley_leave)) }
    }
}

@Composable
private fun Page(title: String, status: String, content: @Composable ColumnScope.() -> Unit) {
    Surface(Modifier.fillMaxSize()) {
        Column(
            Modifier.fillMaxSize().safeDrawingPadding().verticalScroll(rememberScrollState()).padding(24.dp),
            Arrangement.spacedBy(12.dp, Alignment.CenterVertically), Alignment.CenterHorizontally,
        ) {
            Text(title, style = MaterialTheme.typography.headlineSmall, textAlign = TextAlign.Center)
            Text(
                status, Modifier.testTag("status").semantics { liveRegion = LiveRegionMode.Polite },
                color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center,
            )
            content()
        }
    }
}

@Composable
private fun Person(name: String, status: String, active: Boolean) {
    val colors = MaterialTheme.colorScheme
    Card(
        Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(if (active) colors.primaryContainer else colors.surfaceVariant),
    ) {
        Row(Modifier.fillMaxWidth().padding(16.dp), Arrangement.SpaceBetween) {
            Text(name, style = MaterialTheme.typography.titleMedium)
            Text(status)
        }
    }
}

@StringRes
private fun CallState.label(): Int = when (phase) {
    Phase.Joining -> R.string.parley_joining
    Phase.Waiting -> R.string.parley_waiting
    Phase.Connecting -> R.string.parley_connecting
    Phase.Connected -> R.string.parley_connected
    Phase.Reconnecting -> R.string.parley_reconnecting
    Phase.Finished -> when (end) {
        End.Removed -> R.string.parley_end_removed
        End.Ended -> R.string.parley_end_ended
        End.Replaced -> R.string.parley_end_replaced
        End.Waiting -> R.string.parley_end_waiting
        End.Unauthorized -> R.string.parley_end_unauthorized
        End.Disconnected -> R.string.parley_end_disconnected
        End.Closed, null -> R.string.parley_end_closed
    }
}

@StringRes
private fun Route.label(): Int = when (this) {
    Route.Bluetooth -> R.string.parley_route_bluetooth
    Route.Wired -> R.string.parley_route_wired
    Route.Earpiece -> R.string.parley_route_earpiece
    Route.Speaker -> R.string.parley_route_speaker
}
