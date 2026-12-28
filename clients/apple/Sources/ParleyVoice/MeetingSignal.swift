import Foundation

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

public enum MeetingError: Error, Sendable {
    case invalidTicket, notJoined, invalidSignal, permissionDenied, unavailable, waiting, syncing
}

/// 一次性票不复用、不持久化；地址和票都取自可信业务后端。
public struct MeetingTicket: Sendable, CustomStringConvertible, CustomDebugStringConvertible {
    let url: URL
    let token: String
    public var description: String { "MeetingTicket(<redacted>)" }
    public var debugDescription: String { description }

    public init(url: URL, token: String, protocolName: String) throws {
        try ApplicationKeyInClient.check(token)
        guard protocolName == "parley-rtc.v2", !token.isEmpty, token.utf8.count <= 4096,
              Self.safe(url, tls: "wss", local: "ws"), url.query == nil else { throw MeetingError.invalidTicket }
        self.url = url
        self.token = token
    }

    static func safe(_ url: URL, tls: String, local: String) -> Bool {
        guard let host = url.host?.lowercased(), !host.isEmpty, url.user == nil, url.password == nil,
              url.fragment == nil else { return false }
        return url.scheme == tls || (url.scheme == local && ["localhost", "127.0.0.1", "[::1]", "::1"].contains(host))
    }
}

public struct MeetingTicketSource: Sendable {
    let fetch: @Sendable () async throws -> MeetingTicket

    public init(fetch: @escaping @Sendable () async throws -> MeetingTicket) { self.fetch = fetch }

    /// 从应用自己的服务端签票。客户端不持有 Parley 应用密钥。
    public static func endpoint(_ url: URL, bearer: String? = nil) throws -> Self {
        try ApplicationKeyInClient.check(bearer)
        guard MeetingTicket.safe(url, tls: "https", local: "http") else { throw MeetingError.invalidTicket }
        return Self {
            let (data, status) = try await HTTP.post(url, bearer: bearer)
            switch status {
            case 200: break
            case 401: throw TicketRefusal.unauthorized
            case 403: throw TicketRefusal.removed
            case 404, 410: throw TicketRefusal.ended
            default: throw URLError(.badServerResponse)
            }
            struct Reply: Decodable { var state, `protocol`, url, token: String? }
            let reply = try JSONDecoder().decode(Reply.self, from: data)
            if reply.state == "waiting" { throw MeetingError.waiting }
            if reply.state == "syncing" { throw MeetingError.syncing }
            guard let name = reply.protocol, let token = reply.token, let url = reply.url.flatMap(URL.init(string:)) else {
                throw MeetingError.invalidTicket
            }
            return try MeetingTicket(url: url, token: token, protocolName: name)
        }
    }
}

struct MeetingSignal: Decodable {
    let type: String
    let receptionReports, videoLayers: Bool?
    let identity, sid, id, sdp, reason, layer: String?
    let participants: [MeetingParticipant]?

    static func read(_ socket: URLSessionWebSocketTask) async throws -> Self {
        let data: Data
        switch try await socket.receive() {
        case .string(let string): data = Data(string.utf8)
        case .data(let bytes): data = bytes
        @unknown default: throw MeetingError.invalidSignal
        }
        return try JSONDecoder().decode(Self.self, from: data)
    }

    static func write(_ message: [String: String], to socket: URLSessionWebSocketTask) async throws {
        try await socket.send(.string(String(decoding: try JSONEncoder().encode(message), as: UTF8.self)))
    }
}

struct FirstMediaMessage: Encodable {
    struct Observation: Encodable { let elapsedMs: Int; let path: String }
    let type = "first-media"
    let id: String
    let first: Observation
}
