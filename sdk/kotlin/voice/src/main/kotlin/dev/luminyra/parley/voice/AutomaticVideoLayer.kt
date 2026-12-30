package dev.luminyra.parley.voice

internal data class VideoReception(val packets: Long, val lost: Long, val frames: Long, val freezes: Long, val ssrc: String, val freezeDuration: Double = 0.0)

/** 每条自动订阅单独计算窗口；新 PeerConnection 的累计计数从头开始。 */
internal class AutomaticVideoLayer {
    var target = MeetingVideoLayer.High
        private set
    private var healthy = 0
    private var bad = 0
    private var required = 8
    private var probing = false

    fun resetWindows() { healthy = 0; bad = 0 }

    fun failedProbe(): Boolean {
        if (!probing || target != MeetingVideoLayer.High) return false
        required = minOf(32, required * 2)
        lower()
        return true
    }

    private fun lower() {
        target = MeetingVideoLayer.Low
        probing = false
        resetWindows()
    }

    fun observe(a: VideoReception?, b: VideoReception?, screen: Boolean): Boolean {
        if (a == null || b == null || a.ssrc != b.ssrc || b.packets < a.packets || b.frames < a.frames) { resetWindows(); return false }
        val received = b.packets - a.packets
        val lost = maxOf(0L, b.lost - a.lost)
        val stalled = b.frames == a.frames && (b.freezes > a.freezes || b.freezeDuration > a.freezeDuration || (!screen && (a.frames > 0 || received == 0L)))
        if (stalled || (lost > 0 && lost.toDouble() / (lost + received) >= .08)) {
            healthy = 0; bad++
            if (target == MeetingVideoLayer.High && bad >= 2) {
                if (!failedProbe()) lower()
                return true
            }
        } else if (b.frames > a.frames) {
            bad = 0; healthy++
            if (target == MeetingVideoLayer.Low && healthy >= required) { target = MeetingVideoLayer.High; probing = true; resetWindows(); return true }
            if (target == MeetingVideoLayer.High && healthy >= 8) { required = 8; probing = false }
        } else resetWindows()
        return false
    }
}
