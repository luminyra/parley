import Foundation

/// 一次性媒体票，最长 90 秒。不要写进日志、网址或磁盘。
public struct VoiceTicket: Sendable, Equatable, CustomStringConvertible, CustomDebugStringConvertible {
    public let url: URL
    public let token: String

    public init(url: URL, token: String) {
        self.url = url
        self.token = token
    }

    public var description: String { "VoiceTicket(\(url.host() ?? "?"), token: <redacted>)" }
    public var debugDescription: String { description }
}

/// 业务后端对一次领票的答复。
public enum TicketAnswer: Sendable, Equatable {
    case ticket(VoiceTicket)
    /// 还没放行，留在等候室。
    case waiting
    /// 权限正在切换，稍后再领。
    case syncing
}

/// 业务后端明确拒绝，不再重试。
public enum TicketRefusal: Error, Sendable, Equatable {
    case unauthorized, removed, ended
}

/// 把 Parley 应用密钥（`parley_sk_…`）当成了用户凭证。没有发出任何请求，错误里也不带密钥。
///
/// 这把密钥只能留在业务后端。它若已经写进发布过的 App，要在后端换掉。
public struct ApplicationKeyInClient: LocalizedError, Sendable, Equatable {
    public init() {}
    public var errorDescription: String? { "这里要填用户自己的凭证，不能用 Parley 应用密钥" }

    static func check(_ credential: String?) throws(ApplicationKeyInClient) {
        // 前后带空格或 Bearer 也算。
        if credential?.contains("parley_sk_") == true { throw ApplicationKeyInClient() }
    }
}

/// 每次连接（含重连）都从这里重新领票。
public struct TicketSource: Sendable {
    let fetch: @Sendable () async throws -> TicketAnswer

    /// 抛 ``TicketRefusal`` 会终止会议，抛其他错误按网络故障重试。
    public init(fetch: @escaping @Sendable () async throws -> TicketAnswer) {
        self.fetch = fetch
    }

    /// `POST` 到接入应用自己的后端，或 Parley 的 `/v1/guest/ticket`。
    ///
    /// `bearer` 是这位用户自己的登录凭证或访客 credential。传应用密钥会抛 ``ApplicationKeyInClient``，不发请求。
    public static func endpoint(_ url: URL, bearer: String? = nil) throws(ApplicationKeyInClient) -> TicketSource {
        try ApplicationKeyInClient.check(bearer)
        return checked(url, bearer: bearer)
    }

    /// `bearer` 必须已经查过。
    fileprivate static func checked(_ url: URL, bearer: String?) -> TicketSource {
        TicketSource {
            let (data, status) = try await HTTP.post(url, bearer: bearer)
            return try decode(data, status: status)
        }
    }

    static func decode(_ data: Data, status: Int) throws -> TicketAnswer {
        switch status {
        case 200: break
        case 401: throw TicketRefusal.unauthorized
        case 403: throw TicketRefusal.removed
        case 404, 410: throw TicketRefusal.ended
        default: throw URLError(.badServerResponse)
        }
        struct Body: Decodable { var state, `protocol`, url, token: String? }
        let body = try JSONDecoder().decode(Body.self, from: data)
        switch body.state {
        case "waiting": return .waiting
        case "syncing": return .syncing
        default: break
        }
        // 协议不符就不连：LiveKit 模式的票字段相同，但说的不是同一种信令。
        guard body.protocol == "parley-rtc.v1", let token = body.token, !token.isEmpty,
              let url = body.url.flatMap(URL.init(string:)), url.host() != nil,
              ["ws", "wss"].contains(url.scheme) else { throw URLError(.cannotParseResponse) }
        return .ticket(VoiceTicket(url: url, token: token))
    }
}

/// 免注册访客：用邀请换本场凭证，再凭它领票和退席。
public struct ParleyGuest: Sendable {
    private let base: URL
    private let credential: String

    /// `credential` 只在兑换时返回一次。需要在 App 重启后继续，就由接入方存进钥匙串。
    public init(base: URL, credential: String) throws(ApplicationKeyInClient) {
        try ApplicationKeyInClient.check(credential)
        self.base = base
        self.credential = credential
    }

    public static func redeem(at base: URL, invitation: String, displayName: String) async throws -> ParleyGuest {
        try ApplicationKeyInClient.check(invitation)
        let body = try JSONEncoder().encode(["displayName": displayName])
        let (data, status) = try await HTTP.post(base.appending(path: "v1/guest/redeem"), bearer: invitation, body: body)
        switch status {
        case 200: break
        case 401: throw TicketRefusal.unauthorized
        case 404, 410: throw TicketRefusal.ended
        default: throw URLError(.badServerResponse)
        }
        struct Body: Decodable { let credential: String }
        return try ParleyGuest(base: base, credential: try JSONDecoder().decode(Body.self, from: data).credential)
    }

    public var tickets: TicketSource { .checked(base.appending(path: "v1/guest/ticket"), bearer: credential) }

    /// 主动归还席位，之后要重新等主持人放行。断开媒体用 ``VoiceCall/leave()``，两者互不代替。
    public func leave() async throws {
        let (_, status) = try await HTTP.post(base.appending(path: "v1/guest/leave"), bearer: credential)
        guard status == 200 else { throw URLError(.badServerResponse) }
    }
}

enum HTTP {
    /// 不落盘缓存，不跟随重定向：凭证只发给指定的地址。
    private static let session: URLSession = {
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.timeoutIntervalForRequest = 6
        config.timeoutIntervalForResource = 6
        return URLSession(configuration: config, delegate: NoRedirect(), delegateQueue: nil)
    }()

    private final class NoRedirect: NSObject, URLSessionTaskDelegate {
        func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                        newRequest request: URLRequest) async -> URLRequest? { nil }
    }

    static func post(_ url: URL, bearer: String?, body: Data? = nil) async throws -> (Data, Int) {
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.httpBody = body
        if body != nil { request.setValue("application/json", forHTTPHeaderField: "Content-Type") }
        if let bearer { request.setValue("Bearer \(bearer)", forHTTPHeaderField: "Authorization") }
        let (data, response) = try await session.data(for: request)
        return (data, (response as? HTTPURLResponse)?.statusCode ?? 0)
    }
}
