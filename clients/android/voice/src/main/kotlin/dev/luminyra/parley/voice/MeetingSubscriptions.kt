package dev.luminyra.parley.voice

data class MeetingSubscriptions(val desired: Set<String>, val subscribe: Set<String>, val unsubscribe: Set<String>)

/** 保留远端音频和共享屏幕，摄像头仅订阅可见成员。传入上次成功应用的轨道集合。 */
fun planMeetingSubscriptions(
    participants: List<MeetingParticipant>,
    localIdentity: String,
    visible: Set<String>,
    current: Set<String> = emptySet(),
): MeetingSubscriptions {
    val desired = buildSet {
        for (member in participants) {
            if (member.identity == localIdentity) continue
            for (track in member.tracks) {
                if (track.source != MeetingSource.Camera || member.identity in visible) add(track.id)
            }
        }
    }
    return MeetingSubscriptions(desired, desired - current, current - desired)
}
