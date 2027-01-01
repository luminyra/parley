package dev.luminyra.parley.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class VideoEncodingsTest {
    @Test fun `两层帧率相同且只有低层限制码率`() {
        val (low, high) = checkNotNull(videoEncodings(640, 360))
        assertEquals(listOf("low", "high"), listOf(low.rid, high.rid))
        assertEquals(high.maxFramerate, low.maxFramerate)
        assertEquals(listOf(2.0, 1.0), listOf(low.scaleResolutionDownBy, high.scaleResolutionDownBy))
        assertEquals(76_800, low.maxBitrateBps)
        assertNull(high.maxBitrateBps)
        assertEquals(320_000, checkNotNull(videoEncodings(1080, 1920)).first().maxBitrateBps)
    }

    @Test fun `画面太小时只发一层`() {
        assertNull(videoEncodings(479, 270))
        assertNull(videoEncodings(640, 269))
    }
}
