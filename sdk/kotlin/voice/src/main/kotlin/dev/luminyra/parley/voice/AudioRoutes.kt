package dev.luminyra.parley.voice

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioDeviceCallback
import android.media.AudioDeviceInfo
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** 声音从哪里出，按默认的优先顺序排。 */
enum class Route { Bluetooth, Wired, Earpiece, Speaker }

data class RouteState(val available: List<Route> = emptyList(), val selected: Route? = null)

/** 通话期间占用系统音频，关闭后还原。都在主线程上调。 */
internal interface AudioRoutes {
    val state: StateFlow<RouteState>

    /** [onInterrupted]：电话等抢走了音频焦点。 */
    fun open(onInterrupted: () -> Unit)
    fun select(route: Route)
    fun close()
}

internal fun routeOf(type: Int): Route? = when (type) {
    AudioDeviceInfo.TYPE_BLUETOOTH_SCO, AudioDeviceInfo.TYPE_BLE_HEADSET, AudioDeviceInfo.TYPE_HEARING_AID -> Route.Bluetooth
    AudioDeviceInfo.TYPE_WIRED_HEADSET, AudioDeviceInfo.TYPE_WIRED_HEADPHONES, AudioDeviceInfo.TYPE_USB_HEADSET -> Route.Wired
    AudioDeviceInfo.TYPE_BUILTIN_EARPIECE -> Route.Earpiece
    AudioDeviceInfo.TYPE_BUILTIN_SPEAKER -> Route.Speaker
    else -> null
}

/** 本人选过的设备还在就用它，否则按 [Route] 的顺序。 */
internal fun pickRoute(available: Collection<Route>, preferred: Route?): Route? =
    preferred?.takeIf { it in available } ?: available.minOrNull()

internal class SystemAudioRoutes(context: Context) : AudioRoutes {
    private val audio = checkNotNull(context.getSystemService(AudioManager::class.java))
    private val mutable = MutableStateFlow(RouteState())
    override val state: StateFlow<RouteState> = mutable.asStateFlow()

    private var preferred: Route? = null
    private var focus: AudioFocusRequest? = null
    private var devicesRegistered = false
    private val devices = object : AudioDeviceCallback() {
        override fun onAudioDevicesAdded(added: Array<out AudioDeviceInfo>?) = refresh()
        override fun onAudioDevicesRemoved(removed: Array<out AudioDeviceInfo>?) = refresh()
    }

    override fun open(onInterrupted: () -> Unit) {
        if (focus != null) return
        val main = Handler(Looper.getMainLooper())
        val request = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT)
            .setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build(),
            )
            .setOnAudioFocusChangeListener({ change ->
                if (change == AudioManager.AUDIOFOCUS_LOSS || change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT) onInterrupted()
            }, main)
            .build()
        focus = request
        audio.requestAudioFocus(request)
        audio.mode = AudioManager.MODE_IN_COMMUNICATION
        audio.registerAudioDeviceCallback(devices, main)
        devicesRegistered = true
        refresh()
    }

    override fun select(route: Route) {
        preferred = route
        refresh()
    }

    override fun close() {
        val request = focus ?: return
        focus = null
        preferred = null
        if (devicesRegistered) releaseResource("音频设备监听") { audio.unregisterAudioDeviceCallback(devices) }
        devicesRegistered = false
        releaseResource("音频路由") {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) audio.clearCommunicationDevice() else useLegacy(null)
        }
        releaseResource("通信模式") { audio.mode = AudioManager.MODE_NORMAL }
        releaseResource("音频焦点") { audio.abandonAudioFocusRequest(request) }
        mutable.value = RouteState()
    }

    private fun refresh() {
        if (focus == null) return
        val found: List<AudioDeviceInfo> = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            audio.availableCommunicationDevices
        } else {
            audio.getDevices(AudioManager.GET_DEVICES_OUTPUTS).toList()
        }
        val byRoute = found.mapNotNull { device -> routeOf(device.type)?.let { it to device } }
            .distinctBy { it.first }.toMap().toMutableMap()
        // 插着耳机时系统不会再走听筒。
        if (Route.Wired in byRoute) byRoute -= Route.Earpiece
        var target = pickRoute(byRoute.keys, preferred)
        if (target != null && target != mutable.value.selected) {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                // 切换失败时显示系统实际在用的。
                if (!audio.setCommunicationDevice(byRoute.getValue(target))) {
                    target = audio.communicationDevice?.let { routeOf(it.type) }
                }
            } else {
                useLegacy(target)
            }
        }
        mutable.value = RouteState(byRoute.keys.sorted(), target)
    }

    @Suppress("DEPRECATION") // Android 12 以前只有这组接口。
    private fun useLegacy(route: Route?) {
        val bluetooth = route == Route.Bluetooth
        if (bluetooth) audio.startBluetoothSco() else if (audio.isBluetoothScoOn) audio.stopBluetoothSco()
        audio.isBluetoothScoOn = bluetooth
        audio.isSpeakerphoneOn = route == Route.Speaker
    }
}
