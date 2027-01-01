package dev.luminyra.parley.voice

import android.content.Context
import android.media.AudioAttributes
import dev.luminyra.parley.PeerEvent
import dev.luminyra.parley.PeerFactory
import dev.luminyra.parley.VoicePeer
import kotlin.coroutines.resume
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import org.webrtc.AudioSource
import org.webrtc.AudioTrack
import org.webrtc.DataChannel
import org.webrtc.IceCandidate
import org.webrtc.MediaConstraints
import org.webrtc.MediaStream
import org.webrtc.PeerConnection
import org.webrtc.PeerConnectionDependencies
import org.webrtc.PeerConnectionFactory
import org.webrtc.RtpSender
import org.webrtc.RtpTransceiver
import org.webrtc.SdpObserver
import org.webrtc.SessionDescription
import org.webrtc.audio.JavaAudioDeviceModule

/** [ice] 是 TURN/STUN 配置，本机直连不用填。[audio] 只给测试换音源和取解码后的声音。 */
class WebRtcPeers internal constructor(
    context: Context,
    private val ice: List<PeerConnection.IceServer>,
    private val audio: JavaAudioDeviceModule.Builder.() -> Unit,
) : PeerFactory {
    constructor(context: Context, ice: List<PeerConnection.IceServer> = emptyList()) : this(context, ice, {})

    private val app = context.applicationContext

    override fun create(): VoicePeer = WebRtcPeer(app, ice, audio)
}

/** libwebrtc 的调用会等它自己的线程，都放到 IO 上，不占主线程，也不在它的回调里调。 */
private class WebRtcPeer(
    private val app: Context,
    private val ice: List<PeerConnection.IceServer>,
    private val audio: JavaAudioDeviceModule.Builder.() -> Unit,
) : VoicePeer {
    override val events = Channel<PeerEvent>(Channel.UNLIMITED)
    private val gathered = Gathering()

    private var device: JavaAudioDeviceModule? = null
    private var factory: PeerConnectionFactory? = null
    private var connection: PeerConnection? = null
    private var sender: RtpSender? = null
    private var source: AudioSource? = null
    private var track: AudioTrack? = null
    private var packets = 0L

    override suspend fun offer(): String = withContext(Dispatchers.IO) {
        RelayTrust.shared.prepare(ice)
        PeerConnectionFactory.initialize(
            PeerConnectionFactory.InitializationOptions.builder(app).createInitializationOptions(),
        )
        val device = JavaAudioDeviceModule.builder(app)
            .setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build(),
            )
            .setAudioRecordErrorCallback(RecordErrors())
            .apply(audio)
            .createAudioDeviceModule()
            .also { this@WebRtcPeer.device = it }
        device.setAudioRecordEnabled(false)
        val factory = PeerConnectionFactory.builder().setAudioDeviceModule(device).createPeerConnectionFactory()
            .also { this@WebRtcPeer.factory = it }
        val dependencies = PeerConnectionDependencies.builder(Observer())
            .setSSLCertificateVerifier(RelayTrust.shared).createPeerConnectionDependencies()
        val connection = checkNotNull(factory.createPeerConnection(PeerConnection.RTCConfiguration(ice), dependencies))
            .also { this@WebRtcPeer.connection = it }
        val source = factory.createAudioSource(MediaConstraints()).also { this@WebRtcPeer.source = it }
        val track = factory.createAudioTrack("microphone", source).also { this@WebRtcPeer.track = it }
        sender = connection.addTransceiver(
            track, RtpTransceiver.RtpTransceiverInit(RtpTransceiver.RtpTransceiverDirection.SEND_RECV),
        ).sender
        describe { connection.setLocalDescription(it) }
        send(false)
        gathered.await()
        connection.localDescription.description
    }

    override suspend fun accept(answer: String) = withContext(Dispatchers.IO) {
        val connection = checkNotNull(connection)
        describe { connection.setRemoteDescription(it, SessionDescription(SessionDescription.Type.ANSWER, answer)) }
    }

    override suspend fun microphone(on: Boolean) = withContext(Dispatchers.IO) { send(on) }

    /**
     * 关麦要两步：停用编码，不再发包；不许用 AudioRecord，真正放开录音设备，系统的麦克风指示随之熄灭。
     * 只靠 setEnabled、摘音轨或停用编码都不够：这个 WebRTC 构建会在协商时自己打开录音。
     */
    private fun send(on: Boolean) {
        val device = checkNotNull(device)
        val sender = checkNotNull(sender)
        if (on) device.setAudioRecordEnabled(true)
        val parameters = sender.parameters
        parameters.encodings.single().active = on
        check(sender.setParameters(parameters))
        if (!on) device.setAudioRecordEnabled(false)
    }

    override suspend fun hearing(): Boolean {
        val connection = connection ?: return false
        val now = suspendCancellableCoroutine { result ->
            connection.getStats { report ->
                val inbound = report.statsMap.values.firstOrNull { it.type == "inbound-rtp" }
                result.resume((inbound?.members?.get("packetsReceived") as? Number)?.toLong() ?: 0)
            }
        }
        return (now > packets).also { packets = now }
    }

    override suspend fun close() = withContext(Dispatchers.IO) {
        connection?.dispose()
        track?.dispose()
        source?.dispose()
        factory?.dispose()
        device?.release()
        events.close()
        Unit
    }

    private suspend fun describe(set: (SdpObserver) -> Unit) {
        val error = suspendCancellableCoroutine { result ->
            set(object : SdpObserver {
                override fun onSetSuccess() = result.resume(null)
                override fun onSetFailure(error: String?) = result.resume(error ?: "SDP")
                override fun onCreateFailure(error: String?) = result.resume(error ?: "SDP")
                override fun onCreateSuccess(description: SessionDescription?) = Unit
            })
        }
        check(error == null) { "设置 SDP 失败" }
    }

    private inner class RecordErrors : JavaAudioDeviceModule.AudioRecordErrorCallback {
        private fun report() {
            events.trySend(PeerEvent.MicrophoneFailed)
        }

        override fun onWebRtcAudioRecordInitError(message: String?) = report()
        override fun onWebRtcAudioRecordStartError(
            code: JavaAudioDeviceModule.AudioRecordStartErrorCode?,
            message: String?,
        ) = report()
        override fun onWebRtcAudioRecordError(message: String?) = report()
    }

    private inner class Observer : PeerConnection.Observer {
        override fun onConnectionChange(state: PeerConnection.PeerConnectionState) {
            when (state) {
                PeerConnection.PeerConnectionState.CONNECTED -> events.trySend(PeerEvent.Connected)
                PeerConnection.PeerConnectionState.DISCONNECTED -> events.trySend(PeerEvent.Disconnected)
                PeerConnection.PeerConnectionState.FAILED -> events.trySend(PeerEvent.Failed)
                else -> Unit
            }
        }

        override fun onIceGatheringChange(state: PeerConnection.IceGatheringState) {
            if (state == PeerConnection.IceGatheringState.COMPLETE) gathered.complete()
        }

        override fun onSignalingChange(state: PeerConnection.SignalingState?) = Unit
        override fun onIceConnectionChange(state: PeerConnection.IceConnectionState?) = Unit
        override fun onIceConnectionReceivingChange(receiving: Boolean) = Unit
        override fun onIceCandidate(candidate: IceCandidate?) {
            candidate?.let { gathered.candidate(it.sdp) }
        }
        override fun onIceCandidatesRemoved(candidates: Array<out IceCandidate>?) = Unit
        override fun onAddStream(stream: MediaStream?) = Unit
        override fun onRemoveStream(stream: MediaStream?) = Unit
        override fun onDataChannel(channel: DataChannel?) = Unit
        override fun onRenegotiationNeeded() = Unit
    }
}
