import Foundation
import ParleyVoice
import Testing

@Test func visibilityAndDepartures() throws {
    let json = """
    [{"identity":"alice","name":"","sid":"a","tracks":[{"id":"mic","source":"microphone"},
    {"id":"cam","source":"camera"},{"id":"share","source":"screen"}]},
    {"identity":"me","name":"","sid":"b","tracks":[{"id":"own","source":"microphone"}]}]
    """
    let members = try JSONDecoder().decode([MeetingParticipant].self, from: Data(json.utf8))
    let first = MeetingSubscriptions(participants: members, localIdentity: "me", visible: [], current: ["mic", "gone"])
    #expect(first.subscribe == ["share"])
    #expect(first.unsubscribe == ["gone"])
    let next = MeetingSubscriptions(participants: members, localIdentity: "me", visible: ["alice"], current: first.desired)
    #expect(next.subscribe == ["cam"])
    #expect(next.unsubscribe.isEmpty)
    let last = MeetingSubscriptions(participants: members, localIdentity: "me", visible: [], current: next.desired)
    #expect(last.unsubscribe == ["cam"])
}
