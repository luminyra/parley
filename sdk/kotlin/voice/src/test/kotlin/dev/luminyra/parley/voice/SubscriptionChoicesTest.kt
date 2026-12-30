package dev.luminyra.parley.voice

import org.junit.Assert.assertEquals
import org.junit.Test

class SubscriptionChoicesTest {
    @Test fun `清晰度仅随同一身份的存续轨恢复旧发端不发送层字段`() {
        val choices = SubscriptionChoices(true)
        val camera = MeetingTrack("camera", MeetingSource.Camera, MeetingVideoLayer.entries)
        choices.join("receiver")
        choices.retain(setOf(camera.id))
        assertEquals(null, choices.layer(camera.copy(layers = listOf(MeetingVideoLayer.Low))))
        assertEquals(MeetingVideoLayer.High, choices.layer(camera))
        choices.prefer(camera.id, MeetingVideoLayer.Low)
        choices.join("receiver")
        assertEquals(MeetingVideoLayer.Low, choices.layer(camera))
        assertEquals(null, choices.layer(camera.copy(layers = emptyList())))
        choices.stopIfKnown(camera.id)
        assertEquals(MeetingVideoLayer.High, choices.layer(camera))
        choices.prefer(camera.id, MeetingVideoLayer.Low)
        choices.retain(emptySet())
        assertEquals(MeetingVideoLayer.High, choices.layer(camera))
        choices.prefer(camera.id, MeetingVideoLayer.Low)
        choices.join("other")
        assertEquals(MeetingVideoLayer.High, choices.layer(camera))
    }

    @Test fun `断线后保留仍在场轨的手动订阅和取消订阅`() {
        for (automatic in listOf(true, false)) {
            val choices = SubscriptionChoices(automatic)
            choices.join("receiver")
            choices.set("camera", !automatic)
            choices.join("receiver")
            choices.retain(setOf("camera", "screen"))
            assertEquals(!automatic, choices.wants("camera"))
            assertEquals(automatic, choices.wants("screen"))
            choices.set("camera", automatic)
            assertEquals(automatic, choices.wants("camera"))
        }
    }

    @Test fun `消失轨道和不同身份或终态不沿用订阅选择`() {
        val choices = SubscriptionChoices(false)
        choices.join("receiver")
        choices.set("old-track", true)
        choices.retain(setOf("replacement"))
        assertEquals(false, choices.wants("old-track"))
        assertEquals(false, choices.wants("replacement"))
        choices.set("camera", true)
        choices.join("other")
        assertEquals(false, choices.wants("camera"))
        choices.set("camera", true)
        choices.clear()
        choices.join("other")
        assertEquals(false, choices.wants("camera"))
    }

    @Test fun `断线期间可以取消上次名单中的轨但不能留下未知轨或离会轨的选择`() {
        for (automatic in listOf(false, true)) {
            val choices = SubscriptionChoices(automatic)
            choices.join("receiver")
            choices.retain(setOf("camera"))
            choices.set("camera", true)
            assertEquals(true, choices.stopIfKnown("camera"))
            assertEquals(false, choices.stopIfKnown("unknown"))
            choices.join("receiver")
            choices.retain(setOf("camera", "unknown"))
            assertEquals(false, choices.wants("camera"))
            assertEquals(automatic, choices.wants("unknown"))
            choices.clear()
            assertEquals(false, choices.stopIfKnown("camera"))
            assertEquals(automatic, choices.wants("camera"))
        }
    }
}
