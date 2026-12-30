package dev.luminyra.parley

import dev.onvoid.webrtc.PeerConnectionFactory
import dev.onvoid.webrtc.PeerConnectionObserver
import dev.onvoid.webrtc.RTCConfiguration
import dev.onvoid.webrtc.RTCIceCandidate
import dev.onvoid.webrtc.RTCIceGatheringState
import dev.onvoid.webrtc.RTCPeerConnection
import dev.onvoid.webrtc.RTCPeerConnectionState
import dev.onvoid.webrtc.RTCRtpTransceiver
import dev.onvoid.webrtc.RTCRtpTransceiverDirection
import dev.onvoid.webrtc.RTCRtpTransceiverInit
import dev.onvoid.webrtc.RTCSdpType
import dev.onvoid.webrtc.RTCSessionDescription
import dev.onvoid.webrtc.RTCStatsType
import dev.onvoid.webrtc.SetSessionDescriptionObserver
import dev.onvoid.webrtc.media.MediaType
import dev.onvoid.webrtc.media.audio.AudioTrack
import dev.onvoid.webrtc.media.audio.AudioTrackSink
import dev.onvoid.webrtc.media.audio.CustomAudioSource
import dev.onvoid.webrtc.media.audio.HeadlessAudioDeviceModule
import java.nio.ByteBuffer
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext

/** 电脑上的对端：真的 libwebrtc，但不碰麦克风和扬声器，发合成音、量收到的音。 */
class JvmPeer(hz: Int, private val meter: ToneMeter) : VoicePeer {
    override val events = Channel<PeerEvent>(Channel.UNLIMITED)
    private val gathered = CompletableDeferred<Unit>()
    private val device = HeadlessAudioDeviceModule()
    private val factory = PeerConnectionFactory(device)
    private val source = CustomAudioSource()
    private val track = factory.createAudioTrack("tone", source)
    private val pump = Executors.newSingleThreadScheduledExecutor()
    private val sink = AudioTrackSink { data, _, rate, channels, _ -> meter.add(data, rate, channels) }
    private var remote: AudioTrack? = null
    private var packets = 0L
    private val connection: RTCPeerConnection = factory.createPeerConnection(RTCConfiguration(), object : PeerConnectionObserver {
        override fun onIceCandidate(candidate: RTCIceCandidate?) = Unit
        override fun onIceGatheringChange(state: RTCIceGatheringState) {
            if (state == RTCIceGatheringState.COMPLETE) gathered.complete(Unit)
        }
        override fun onConnectionChange(state: RTCPeerConnectionState) {
            when (state) {
                RTCPeerConnectionState.CONNECTED -> events.trySend(PeerEvent.Connected)
                RTCPeerConnectionState.DISCONNECTED -> events.trySend(PeerEvent.Disconnected)
                RTCPeerConnectionState.FAILED -> events.trySend(PeerEvent.Failed)
                else -> Unit
            }
        }
        override fun onTrack(transceiver: RTCRtpTransceiver) {
            remote = (transceiver.receiver.track as AudioTrack).also { it.addSink(sink) }
        }
    })
    private val transceiver = connection.addTransceiver(
        MediaType.AUDIO, RTCRtpTransceiverInit().apply { direction = RTCRtpTransceiverDirection.SEND_RECV },
    )

    init {
        val tone = Tone(hz)
        val frame = ByteArray(960)
        pump.scheduleAtFixedRate({
            tone.fill(ByteBuffer.wrap(frame), 48000)
            source.pushAudio(frame, 16, 48000, 1, 480)
        }, 0, 10, TimeUnit.MILLISECONDS)
    }

    override suspend fun offer(): String = withContext(Dispatchers.IO) {
        describe { connection.setLocalDescription(it) }
        gathered.await()
        connection.localDescription.sdp
    }

    override suspend fun accept(answer: String) = withContext(Dispatchers.IO) {
        describe { connection.setRemoteDescription(RTCSessionDescription(RTCSdpType.ANSWER, answer), it) }
    }

    override suspend fun microphone(on: Boolean) = withContext(Dispatchers.IO) {
        transceiver.sender.replaceTrack(if (on) track else null)
    }

    override suspend fun hearing(): Boolean {
        val now = suspendCancellableCoroutine { result ->
            connection.getStats { report ->
                val inbound = report.stats.values.firstOrNull { it.type == RTCStatsType.INBOUND_RTP }
                result.resume((inbound?.attributes?.get("packetsReceived") as? Number)?.toLong() ?: 0)
            }
        }
        return (now > packets).also { packets = now }
    }

    override suspend fun close() = withContext(Dispatchers.IO) {
        pump.shutdown()
        pump.awaitTermination(1, TimeUnit.SECONDS)
        remote?.removeSink(sink)
        transceiver.sender.replaceTrack(null) // 这个库不许释放还挂着的音轨。
        connection.close()
        track.dispose()
        source.dispose()
        factory.dispose()
        device.dispose()
    }

    private suspend fun describe(set: (SetSessionDescriptionObserver) -> Unit) {
        val error = suspendCancellableCoroutine { result ->
            set(object : SetSessionDescriptionObserver {
                override fun onSuccess() = result.resume(null)
                override fun onFailure(error: String?) = result.resume(error ?: "SDP")
            })
        }
        check(error == null) { "$error" }
    }
}
