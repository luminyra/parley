package dev.luminyra.parley.voice

import org.junit.Assert.assertEquals
import org.junit.Test

class SpeakerLevelsTest {
    @Test fun `有声音立即算说话且短停顿不算说完`() {
        val levels = SpeakerLevels()
        levels.hear("a", 0.02, 0)
        assertEquals(emptySet<String>(), levels.speaking)
        levels.hear("a", 0.3, 0)
        levels.hear("b", 0.3, 500)
        assertEquals(setOf("a", "b"), levels.speaking)
        levels.hear("a", 0.0, 699)
        assertEquals(setOf("a", "b"), levels.speaking)
        levels.hear("a", 0.0, 700)
        assertEquals(setOf("b"), levels.speaking)
    }

    @Test fun `关麦立即移除且人多时放慢`() {
        val levels = SpeakerLevels()
        levels.hear("a", 1.0, 0)
        levels.silence("a")
        assertEquals(emptySet<String>(), levels.speaking)
        assertEquals(250L, SpeakerLevels.interval(2))
        assertEquals(1000L, SpeakerLevels.interval(40))
    }
}
