package dev.luminyra.parley.voice

import android.content.Context
import android.os.SystemClock
import android.util.Log
import kotlinx.coroutines.CompletableDeferred
import org.webrtc.AudioSource
import org.webrtc.DataChannel
import org.webrtc.DefaultVideoDecoderFactory
import org.webrtc.EglBase
import org.webrtc.IceCandidate
import org.webrtc.MediaConstraints
import org.webrtc.MediaStream
import org.webrtc.MediaStreamTrack
import org.webrtc.PeerConnection
import org.webrtc.PeerConnectionDependencies
import org.webrtc.PeerConnectionFactory
import org.webrtc.RtpParameters
import org.webrtc.RtpTransceiver
import org.webrtc.SdpObserver
import org.webrtc.SessionDescription
import org.webrtc.SoftwareVideoEncoderFactory
import org.webrtc.SurfaceTextureHelper
import org.webrtc.VideoCapturer
import org.webrtc.VideoSink
import org.webrtc.VideoSource
import org.webrtc.VideoTrack
import org.webrtc.audio.JavaAudioDeviceModule

enum class MeetingSource(val wire: String) { Microphone("microphone"), Camera("camera"), Screen("screen") }

/** 仅在实际开启时调用 [create]；SDK 接管返回的、尚未初始化的采集器。 */
class MeetingCapture(
    val width: Int = 640,
    val height: Int = 360,
    val fps: Int = 20,
    val create: () -> VideoCapturer,
) {
    init { require(width > 0 && height > 0 && fps > 0) }
}

/**
 * 摄像头和屏幕的低、高两层；画面太小时返回空，只发一层。
 * 两层的最大帧率要相同，内置 VP8 才能用一个编码器编出两层。低层靠尺寸和码率省带宽。
 */
internal fun videoEncodings(width: Int, height: Int): List<RtpParameters.Encoding>? {
    if (minOf(width, height) < 270 || maxOf(width, height) < 480) return null
    val low = RtpParameters.Encoding("low", true, 2.0).apply {
        maxBitrateBps = minOf(320_000L, width.toLong() * height / 3).toInt()
    }
    return listOf(low, RtpParameters.Encoding("high", true, 1.0))
}

/** 一场会议共享一个音频设备、编解码器工厂与 EGL 上下文。所有调用在信令的串行调度器上。 */
internal class MeetingMedia(
    private val app: Context,
    private val ice: List<PeerConnection.IceServer>,
    private val sharedEgl: EglBase.Context?,
    private val microphoneFailure: () -> Unit,
) {
    private var egl: EglBase? = null
    private var device: JavaAudioDeviceModule? = null
    private var factory: PeerConnectionFactory? = null

    private fun initialize(): PeerConnectionFactory {
        factory?.let { return it }
        PeerConnectionFactory.initialize(PeerConnectionFactory.InitializationOptions.builder(app).createInitializationOptions())
        try {
            val graphics = EglBase.create(sharedEgl, EglBase.CONFIG_PLAIN).also { egl = it }
            val adm = JavaAudioDeviceModule.builder(app)
                .setAudioRecordErrorCallback(object : JavaAudioDeviceModule.AudioRecordErrorCallback {
                    override fun onWebRtcAudioRecordInitError(message: String?) = microphoneFailure()
                    override fun onWebRtcAudioRecordError(message: String?) = microphoneFailure()
                    override fun onWebRtcAudioRecordStartError(code: JavaAudioDeviceModule.AudioRecordStartErrorCode?, message: String?) = microphoneFailure()
                })
                .createAudioDeviceModule().also { device = it }
            adm.setAudioRecordEnabled(false)
            return PeerConnectionFactory.builder().setAudioDeviceModule(adm)
                // 手机的硬件 VP8 编码器不认分层，只编一路原尺寸画面，还记在低层名下，高层一直没有。内置编码器两层都发。
                .setVideoEncoderFactory(SoftwareVideoEncoderFactory())
                .setVideoDecoderFactory(DefaultVideoDecoderFactory(graphics.eglBaseContext))
                .createPeerConnectionFactory().also { factory = it }
        } catch (e: Exception) {
            close()
            throw e
        }
    }

    inner class Pipe(val id: String, val source: MeetingSource, private val publish: Boolean) {
        private val traceStart = if (Log.isLoggable(FIRST_MEDIA_TAG, Log.DEBUG)) SystemClock.elapsedRealtime() else null

        // 排查首帧时只记相对耗时，不记录票据、SDP、地址或参与者信息。
        fun milestone(phase: String) {
            traceStart?.let { Log.d(FIRST_MEDIA_TAG, "${source.wire} $phase ${SystemClock.elapsedRealtime() - it} ms") }
        }

        private val gathered = Gathering()
        private var pc: PeerConnection? = null
        private var sendTrack: MediaStreamTrack? = null
        private var audio: AudioSource? = null
        private var video: VideoSource? = null
        private var helper: SurfaceTextureHelper? = null
        private var capturer: VideoCapturer? = null
        private var startAttempted = false
        private var renderedVideo: VideoTrack? = null
        private var sink: VideoSink? = null
        private var firstFrameSink: VideoSink? = null
        private var closed = false

        suspend fun offer(capture: MeetingCapture?, videoLayers: Boolean, connectionChanged: (PeerConnection.PeerConnectionState) -> Unit): String {
            RelayTrust.shared.prepare(ice)
            val factory = initialize()
            milestone("factory-ready")
            val observer = object : PeerConnection.Observer {
                override fun onIceGatheringChange(state: PeerConnection.IceGatheringState) {
                    if (state == PeerConnection.IceGatheringState.COMPLETE) gathered.complete()
                }
                override fun onConnectionChange(state: PeerConnection.PeerConnectionState) {
                    connectionChanged(state)
                }
                override fun onSignalingChange(state: PeerConnection.SignalingState?) = Unit
                override fun onIceConnectionChange(state: PeerConnection.IceConnectionState?) = Unit
                override fun onIceConnectionReceivingChange(receiving: Boolean) = Unit
                override fun onIceCandidate(candidate: IceCandidate?) { candidate?.let { gathered.candidate(it.sdp) } }
                override fun onIceCandidatesRemoved(candidates: Array<out IceCandidate>?) = Unit
                override fun onAddStream(stream: MediaStream?) = Unit
                override fun onRemoveStream(stream: MediaStream?) = Unit
                override fun onDataChannel(channel: DataChannel?) = Unit
                override fun onRenegotiationNeeded() = Unit
            }
            val dependencies = PeerConnectionDependencies.builder(observer).setSSLCertificateVerifier(RelayTrust.shared).createPeerConnectionDependencies()
            val connection = checkNotNull(factory.createPeerConnection(PeerConnection.RTCConfiguration(ice), dependencies)).also { pc = it }
            val direction = if (publish) RtpTransceiver.RtpTransceiverDirection.SEND_ONLY else RtpTransceiver.RtpTransceiverDirection.RECV_ONLY
            val layers = capture?.takeIf { videoLayers && publish && source != MeetingSource.Microphone }?.let { videoEncodings(it.width, it.height) }
            val init = if (layers != null) RtpTransceiver.RtpTransceiverInit(direction, emptyList(), layers)
            else RtpTransceiver.RtpTransceiverInit(direction)
            if (publish) {
                val track = if (source == MeetingSource.Microphone) {
                    val src = factory.createAudioSource(MediaConstraints()).also { audio = it }
                    factory.createAudioTrack(id, src)
                } else {
                    val spec = checkNotNull(capture)
                    val cap = spec.create().also { capturer = it }
                    require(cap.isScreencast == (source == MeetingSource.Screen)) { "采集器类型与发布源不匹配" }
                    val src = factory.createVideoSource(cap.isScreencast).also { video = it }
                    val texture = checkNotNull(SurfaceTextureHelper.create("Parley-" + source.wire, checkNotNull(egl).eglBaseContext)).also { helper = it }
                    cap.initialize(texture, app, src.capturerObserver)
                    // 用户的采集器可能在部分启动后因权限变化抛错，仍需尝试停止。
                    startAttempted = true
                    cap.startCapture(spec.width, spec.height, spec.fps)
                    factory.createVideoTrack(id, src)
                }
                sendTrack = track
                renderedVideo = track as? VideoTrack
                sink?.let { renderedVideo?.addSink(it) }
                checkNotNull(connection.addTransceiver(track, init))
                if (source == MeetingSource.Microphone) checkNotNull(device).setAudioRecordEnabled(true)
            } else {
                val kind = if (source == MeetingSource.Microphone) MediaStreamTrack.MediaType.MEDIA_TYPE_AUDIO else MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO
                checkNotNull(connection.addTransceiver(kind, init))
            }
            describe { connection.setLocalDescription(it) }
            milestone("local-description")
            gathered.await()
            milestone("ice-gathered")
            return connection.localDescription.description
        }

        suspend fun answer(sdp: String) {
            val connection = checkNotNull(pc)
            milestone("answer-received")
            describe { connection.setRemoteDescription(it, SessionDescription(SessionDescription.Type.ANSWER, sdp)) }
            milestone("answer-applied")
            if (!publish && source != MeetingSource.Microphone) {
                val track = checkNotNull(connection.receivers.single().track() as? VideoTrack)
                renderedVideo = track
                sink?.let(track::addSink)
            }
        }

        /** 直接等待解码器交付正尺寸帧。取消、超时、退会均先移除临时 sink。 */
        suspend fun firstVideoFrame(): Long {
            val track = checkNotNull(renderedVideo)
            val arrival = CompletableDeferred<Long>()
            val probe = VideoSink { frame ->
                if (!arrival.isCompleted && frame.buffer.width > 0 && frame.buffer.height > 0) {
                    arrival.complete(SystemClock.elapsedRealtime())
                }
            }
            track.addSink(probe)
            firstFrameSink = probe
            return try { arrival.await() } finally { removeFirstFrameSink() }
        }

        private fun removeFirstFrameSink() {
            firstFrameSink?.let { renderedVideo?.removeSink(it) }
            firstFrameSink = null
        }

        suspend fun videoReception(): VideoReception? {
            val result = CompletableDeferred<VideoReception?>()
            checkNotNull(pc).getStats { report ->
                val row = report.statsMap.values.firstOrNull { it.type == "inbound-rtp" && "framesDecoded" in it.members }
                fun counter(name: String) = (row?.members?.get(name) as? Number)?.toLong()
                val packets = counter("packetsReceived"); val lost = counter("packetsLost"); val frames = counter("framesDecoded")
                result.complete(if (row != null && packets != null && lost != null && frames != null)
                    VideoReception(packets, lost, frames, counter("freezeCount") ?: 0, row.id,
                        (row.members["totalFreezesDuration"] as? Number)?.toDouble() ?: 0.0) else null)
            }
            return result.await()
        }

        /** WebRTC 自己量的音量，0 到 1。发送端看采集，接收端看解码。 */
        suspend fun audioLevel(): Double {
            val result = CompletableDeferred<Double>()
            checkNotNull(pc).getStats { report ->
                val row = report.statsMap.values.firstOrNull { (it.type == "inbound-rtp" || it.type == "media-source") && it.members["kind"] == "audio" }
                result.complete((row?.members?.get("audioLevel") as? Number)?.toDouble() ?: 0.0)
            }
            return result.await()
        }

        suspend fun receivedPath(): String? {
            val result = CompletableDeferred<String?>()
            milestone("get-stats")
            checkNotNull(pc).getStats { report ->
                val stats = report.statsMap
                // 视频由 firstVideoFrame 确认。音频仍需排除丢包时生成的补偿样本。
                if (source == MeetingSource.Microphone && stats.values.none { row ->
                        val total = row.members["totalSamplesReceived"] as? Number
                        val concealed = row.members["concealedSamples"] as? Number
                        row.type == "inbound-rtp" && total != null && concealed != null && total.toLong() > concealed.toLong()
                    }) {
                    result.complete(null)
                    return@getStats
                }
                val transport = stats.values.firstOrNull { it.type == "transport" }
                val pair = stats[transport?.members?.get("selectedCandidatePairId") as? String]?.members
                val kinds = listOf("localCandidateId", "remoteCandidateId").map { stats[pair?.get(it) as? String]?.members?.get("candidateType") }
                result.complete(if ("relay" in kinds) "relay" else if (kinds.all { it is String }) "direct" else "unknown")
            }
            return result.await()
        }

        fun bind(value: VideoSink?) {
            if (value === sink) return
            renderedVideo?.let { track -> sink?.let(track::removeSink); value?.let(track::addSink) }
            sink = value
        }

        fun close() {
            if (closed) return
            closed = true
            if (publish && source == MeetingSource.Microphone) releaseResource("录音") { device?.setAudioRecordEnabled(false) }
            releaseResource("渲染目标") { bind(null) }
            releaseResource("首帧检测") { removeFirstFrameSink() }
            sink = null
            renderedVideo = null // 接收轨封装由 PeerConnection 释放。
            if (startAttempted) releaseResource("采集") { capturer?.stopCapture() }
            releaseResource("采集器") { capturer?.dispose() }
            releaseResource("媒体连接") { pc?.dispose() }
            releaseResource("发送轨") { sendTrack?.dispose() }
            releaseResource("音频源") { audio?.dispose() }
            releaseResource("视频源") { video?.dispose() }
            releaseResource("纹理") { helper?.dispose() }
        }
    }

    fun close() {
        releaseResource("媒体工厂") { factory?.dispose() }
        factory = null
        releaseResource("音频设备") { device?.release() }
        device = null
        releaseResource("EGL") { egl?.release() }
        egl = null
    }
}

// 宿主采集器或平台设备释放失败时仍须释放其余资源，避免会后留存摄像头或麦克风。
internal inline fun releaseResource(name: String, release: () -> Unit) {
    try { release() } catch (_: Exception) { Log.w("Parley", "释放" + name + "失败") }
}

private const val FIRST_MEDIA_TAG = "ParleyFirstMedia"

private suspend fun describe(set: (SdpObserver) -> Unit) {
    val done = CompletableDeferred<Unit>()
    set(object : SdpObserver {
        override fun onCreateSuccess(description: SessionDescription?) = Unit
        override fun onSetSuccess() { done.complete(Unit) }
        override fun onSetFailure(error: String?) { done.completeExceptionally(IllegalStateException("设置 SDP 失败")) }
        override fun onCreateFailure(error: String?) = onSetFailure(error)
    })
    done.await()
}
