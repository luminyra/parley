package dev.luminyra.parley.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AutomaticVideoLayerTest {
    private val start = VideoReception(0, 0, 0, 0, "a")
    private val loss = VideoReception(92, 8, 1, 0, "a")
    private val good = VideoReception(93, 7, 1, 0, "a")

    @Test fun 探高失败后延长健康窗口且稳定后恢复() {
        val policy = AutomaticVideoLayer()
        fun windows(sample: VideoReception, count: Int, changesAtEnd: Boolean) {
            for (i in 1..count) assertEquals(i == count && changesAtEnd, policy.observe(start, sample, false))
        }
        assertFalse(policy.failedProbe())
        windows(loss, 2, true)
        windows(good, 8, true)
        assertTrue(policy.failedProbe())
        assertEquals(MeetingVideoLayer.Low, policy.target)
        windows(good, 16, true)
        windows(loss, 2, true)
        windows(good, 32, true)
        assertTrue(policy.failedProbe())
        windows(good, 32, true)
        windows(good, 8, false)
        assertFalse(policy.failedProbe())
        windows(loss, 2, true)
        windows(good, 8, true)
    }

    @Test fun 静止共享屏幕与断流摄像头分开处理() {
        val policy = AutomaticVideoLayer()
        repeat(10) { assertFalse(policy.observe(start, start, true)) }
        assertFalse(policy.observe(start, start, false))
        assertFalse(policy.observe(start, start.copy(ssrc = "b"), false))
        assertFalse(policy.observe(start, start, false))
        assertFalse(policy.observe(good, start, false))
        assertFalse(policy.observe(start, start, false))
        assertTrue(policy.observe(start, start, false))
        assertEquals(MeetingVideoLayer.Low, policy.target)
    }

    @Test fun 有包无帧时根据来源和冻结统计判断() {
        val a = start.copy(packets = 10, frames = 3)
        val b = a.copy(packets = 20)
        val c = a.copy(packets = 30)
        val camera = AutomaticVideoLayer()
        val screen = AutomaticVideoLayer()
        assertFalse(camera.observe(a, b, false))
        assertTrue(camera.observe(b, c, false))
        assertFalse(screen.observe(a, b, true))
        assertFalse(screen.observe(b, c, true))
        val freeze = c.copy(packets = 40, freezes = 1)
        assertFalse(screen.observe(c, freeze, true))
        assertTrue(screen.observe(freeze, freeze.copy(freezeDuration = 1.0), true))
    }
}
