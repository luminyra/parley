package dev.luminyra.parley.voice

/** 谁在说话。有声音立即算开始，连续安静 700 毫秒才算停，免得字句间的停顿让界面闪动。 */
internal class SpeakerLevels {
    private val heard = mutableMapOf<String, Long>()
    val speaking: Set<String> get() = heard.keys.toSet()

    /** [level] 是 WebRTC 统计里的 audioLevel，0 到 1；[now] 是毫秒。 */
    fun hear(sid: String, level: Double, now: Long) {
        if (level > 0.02) heard[sid] = now
        else heard[sid]?.let { if (now - it >= 700) heard.remove(sid) }
    }

    /** 关麦、断线，不等安静的那段时间。 */
    fun silence(sid: String) { heard.remove(sid) }
    fun clear() = heard.clear()

    companion object {
        /** 人多时放慢，每秒最多读 40 次。 */
        fun interval(microphones: Int): Long = maxOf(250L, 25L * microphones)
    }
}
