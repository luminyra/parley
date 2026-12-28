package dev.luminyra.parley

import java.nio.ByteBuffer
import java.nio.ByteOrder
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.sin

/** 合成测试音：响 200 毫秒停 100 毫秒，免得被降噪当成稳定噪声去掉。16 位单声道。 */
class Tone(private val hz: Int) {
    private var at = 0L

    fun fill(buffer: ByteBuffer, rate: Int) {
        val out = buffer.duplicate().order(ByteOrder.LITTLE_ENDIAN)
        out.clear()
        while (out.remaining() >= 2) {
            val on = at % (rate * 3 / 10) < rate / 5
            out.putShort(if (on) (sin(2 * PI * hz * at / rate) * 9000).toInt().toShort() else 0)
            at++
        }
    }
}

/** 在解码后的声音里数有多少段 10 毫秒以 [hz] 为主。 */
class ToneMeter(private val hz: Int, private val others: List<Int>) {
    @Volatile var hits = 0
        private set
    @Volatile var wrong = 0
        private set

    fun add(data: ByteArray, rate: Int, channels: Int) {
        val shorts = ByteBuffer.wrap(data).order(ByteOrder.LITTLE_ENDIAN).asShortBuffer()
        val samples = DoubleArray(shorts.remaining() / channels) { shorts.get(it * channels).toDouble() }
        val total = samples.sumOf { it * it }
        if (samples.isEmpty() || total / samples.size < 300.0 * 300.0) return
        fun share(tone: Int): Double {
            var re = 0.0
            var im = 0.0
            for ((i, v) in samples.withIndex()) {
                re += v * cos(2 * PI * tone * i / rate)
                im += v * sin(2 * PI * tone * i / rate)
            }
            return 2 * (re * re + im * im) / (samples.size * total)
        }
        if (share(hz) > 0.6) hits++
        if (others.any { share(it) > 0.6 }) wrong++
    }
}
