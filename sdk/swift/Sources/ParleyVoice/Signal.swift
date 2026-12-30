import Foundation

/// 会议为什么停了。都是终态，不会自动重连。
public enum VoiceEnd: Sendable, Equatable {
    /// 本人离开。
    case left
    /// 被主持人移出，或没有获准入会。
    case removed
    /// 会议已结束。
    case ended
    /// 同一身份在别的设备入会了。
    case replaced
    /// 凭证失效，要重新登录或重新邀请。
    case unauthorized
    /// 重连次数用完。
    case disconnected
    /// 没有麦克风权限。
    case microphoneDenied
    /// 系统不给音频会话，例如正在打电话。
    case audioUnavailable
    /// 节点关闭了连接，原因未知。
    case closed

    /// 本人处理后可以再试的几种。
    public var canRejoin: Bool {
        switch self {
        case .disconnected, .microphoneDenied, .audioUnavailable, .closed: true
        case .left, .removed, .ended, .replaced, .unauthorized: false
        }
    }
}

/// parley-rtc.v1 的节点消息。
enum SignalMessage: Equatable {
    case answer(sdp: String, microphone: Bool)
    case permissions(microphone: Bool)
    case leave(VoiceEnd)

    init(_ data: Data) throws {
        struct Body: Decodable { let type: String; let sdp: String?; let microphone: Bool?; let reason: String? }
        let body = try JSONDecoder().decode(Body.self, from: data)
        switch (body.type, body.sdp, body.microphone) {
        case let ("answer", sdp?, microphone?): self = .answer(sdp: sdp, microphone: microphone)
        case let ("permissions", _, microphone?): self = .permissions(microphone: microphone)
        case ("leave", _, _):
            self = .leave(["removed": .removed, "ended": .ended, "replaced": .replaced][body.reason ?? ""] ?? .closed)
        default: throw URLError(.cannotParseResponse)
        }
    }

    static func offer(token: String, sdp: String) throws -> String {
        String(decoding: try JSONEncoder().encode(["type": "offer", "token": token, "sdp": sdp]), as: UTF8.self)
    }
}
