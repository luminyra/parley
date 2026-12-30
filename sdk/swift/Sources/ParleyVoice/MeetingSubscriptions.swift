public enum MeetingSource: String, Sendable, Codable, CaseIterable { case microphone, camera, screen }
public enum MeetingVideoLayer: String, Sendable, Codable { case low, high }

public struct MeetingParticipant: Decodable, Sendable, Equatable {
    public struct Track: Decodable, Sendable, Equatable, Identifiable {
        public let id: String
        public let source: MeetingSource
        private let declaredLayers: [String]?
        enum CodingKeys: String, CodingKey { case id, source, declaredLayers = "layers" }
        public var layers: [MeetingVideoLayer] { (declaredLayers ?? []).compactMap(MeetingVideoLayer.init(rawValue:)) }
    }
    public let identity, name, sid: String
    public let tracks: [Track]
}

/// 保留远端音频和共享屏幕，摄像头仅订阅可见成员。
public struct MeetingSubscriptions: Sendable {
    public let desired, subscribe, unsubscribe: Set<String>

    public init(participants: [MeetingParticipant], localIdentity: String,
                visible: Set<String>, current: Set<String> = []) {
        var tracks = Set<String>()
        for member in participants where member.identity != localIdentity {
            for track in member.tracks where track.source != .camera || visible.contains(member.identity) {
                tracks.insert(track.id)
            }
        }
        desired = tracks
        subscribe = tracks.subtracting(current)
        unsubscribe = current.subtracting(tracks)
    }
}
