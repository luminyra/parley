package dev.luminyra.parley.voice

import org.junit.Assert.assertEquals
import org.junit.Test

class MeetingSubscriptionsTest {
    @Test fun visibilityAndDepartures() {
        val remote = MeetingParticipant("alice", "", "a", listOf(
            MeetingTrack("mic", MeetingSource.Microphone), MeetingTrack("cam", MeetingSource.Camera),
            MeetingTrack("share", MeetingSource.Screen),
        ))
        val members = listOf(remote, remote.copy(identity = "me", tracks = listOf(MeetingTrack("own", MeetingSource.Microphone))))
        val first = planMeetingSubscriptions(members, "me", emptySet(), setOf("mic", "gone"))
        assertEquals(setOf("share"), first.subscribe)
        assertEquals(setOf("gone"), first.unsubscribe)
        val next = planMeetingSubscriptions(members, "me", setOf("alice"), first.desired)
        assertEquals(setOf("cam"), next.subscribe)
        assertEquals(emptySet<String>(), next.unsubscribe)
        assertEquals(setOf("cam"), planMeetingSubscriptions(members, "me", emptySet(), next.desired).unsubscribe)
    }
}
