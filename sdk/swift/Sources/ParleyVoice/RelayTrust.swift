import Foundation
import Network
@preconcurrency import WebRTC

/// 中继（turns:）的证书交给系统验证。WebRTC 只认编译时带上的少数根证书，不含 Let's Encrypt，
/// 又只把站点证书交给验证器，缺了中间证书没法单独验。所以先由系统连一次中继，
/// 证书链和域名都验过，记下它的站点证书；WebRTC 连接时只认记下的这些。
final class RelayTrust: NSObject, RTCSSLCertificateVerifier, @unchecked Sendable {
    static let shared = RelayTrust()

    struct Host: Hashable, Sendable {
        let name: String
        let port: UInt16

        /// 只认 turns:，其它地址不用证书。
        init?(_ url: String) {
            guard url.lowercased().hasPrefix("turns:") else { return nil }
            let place = url.dropFirst(6).prefix { $0 != "?" }
            guard let parts = URLComponents(string: "turns://" + place), let host = parts.host, !host.isEmpty,
                  let port = UInt16(exactly: parts.port ?? 5349), port > 0 else { return nil }
            name = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]"))
            self.port = port
        }
    }

    private let lock = NSLock()
    /// 都只在 lock 里用。
    private var known: [Host: Data] = [:]
    private var asking: [Host: Task<Void, Never>] = [:]
    private let ask: @Sendable (Host) async -> Data?

    init(ask: @escaping @Sendable (Host) async -> Data? = RelayTrust.certificate) { self.ask = ask }

    /// 收集候选之前叫。验过的不再连；没验过就照常继续，那个中继会连不上。
    func prepare(_ ice: VoiceICE) async {
        let hosts = Set(ice.servers.flatMap(\.urls).compactMap(Host.init))
        for task in hosts.compactMap(task) { await task.value }
    }

    private func task(_ host: Host) -> Task<Void, Never>? {
        lock.withLock {
            if known[host] != nil { return nil }
            if let task = asking[host] { return task }
            let task = Task { [self] in
                let found = await ask(host)
                lock.withLock {
                    known[host] = found
                    asking[host] = nil
                }
            }
            asking[host] = task
            return task
        }
    }

    /// 在 WebRTC 的网络线程上叫，不能等。证书换过就忘掉旧的，下次连接前重新验。
    func verify(_ certificate: Data) -> Bool {
        lock.withLock {
            if known.values.contains(certificate) { return true }
            known.removeAll()
            return false
        }
    }

    /// 系统验过的站点证书。连不上、验不过、超过 5 秒都返回空。
    private static func certificate(_ host: Host) async -> Data? {
        guard let port = NWEndpoint.Port(rawValue: host.port) else { return nil }
        let connection = NWConnection(host: .init(host.name), port: port, using: .tls)
        let (states, out) = AsyncStream<NWConnection.State>.makeStream()
        connection.stateUpdateHandler = { out.yield($0) }
        connection.start(queue: .global(qos: .userInitiated))
        let timer = Task {
            try? await Task.sleep(for: .seconds(5))
            out.finish()
        }
        defer {
            timer.cancel()
            connection.cancel()
        }
        for await state in states {
            switch state {
            case .ready:
                guard let tls = connection.metadata(definition: NWProtocolTLS.definition) as? NWProtocolTLS.Metadata else { return nil }
                var leaf: Data?
                sec_protocol_metadata_access_peer_certificate_chain(tls.securityProtocolMetadata) { certificate in
                    if leaf == nil { leaf = SecCertificateCopyData(sec_certificate_copy_ref(certificate).takeRetainedValue()) as Data }
                }
                return leaf
            case .failed, .waiting, .cancelled: return nil
            default: break
            }
        }
        return nil
    }
}
