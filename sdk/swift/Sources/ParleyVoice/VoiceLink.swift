import Foundation
@preconcurrency import WebRTC

/// TURN / STUN。凭证由业务后端临时下发，不要写死在 App 里。
public struct VoiceICE: Sendable {
    public struct Server: Sendable {
        let urls: [String]
        let username, credential: String?

        public init(urls: [String], username: String? = nil, credential: String? = nil) {
            self.urls = urls
            self.username = username
            self.credential = credential
        }
    }

    public var servers: [Server]
    public var relayOnly: Bool

    public init(servers: [Server] = [], relayOnly: Bool = false) {
        self.servers = servers
        self.relayOnly = relayOnly
    }
}

enum LinkEvent: Equatable {
    /// ICE 和 DTLS 都通了，不是信令通了。
    case connected
    case permission(Bool)
    /// 空的表示网络问题，可以换票重连。
    case finished(VoiceEnd?)
}

/// 收到的对方声音。
struct Inbound: Sendable, Equatable {
    var packets = 0
    var level = 0.0
    var codec = ""
    var path = ""
}

/// 一张票对应的一条 WebSocket 和一条 PeerConnection，断了就丢弃，不复用。
@MainActor protocol VoiceLink: AnyObject {
    var events: AsyncStream<LinkEvent> { get }
    func setMicrophone(_ on: Bool)
    func inbound() async -> Inbound
    func close()
}

/// 拆连接、开关音频会话会阻塞，也必须按先后来，所以都排在这条队列上。
let voiceQueue = DispatchQueue(label: "ai.luminyra.parley.voice", qos: .userInitiated)

@MainActor final class WebRTCLink: VoiceLink {
    let events: AsyncStream<LinkEvent>
    private let out: AsyncStream<LinkEvent>.Continuation
    private let observer = PeerObserver()
    private let ice: VoiceICE
    private let pc: RTCPeerConnection
    private let track: RTCAudioTrack
    private let socket: URLSessionWebSocketTask
    private var tasks: [Task<Void, Never>] = []
    private var grace: Task<Void, Never>?
    private var finished = false

    private static let session = URLSession(configuration: .ephemeral)

    /// `device` 只给测试注入合成声音；正式用系统的语音处理单元（自带回声消除）。
    init?(ticket: VoiceTicket, microphone: Bool, ice: VoiceICE, device: (any RTCAudioDevice)? = nil) {
        let factory = device.map { RTCPeerConnectionFactory(encoderFactory: nil, decoderFactory: nil, audioDevice: $0) }
            ?? RTCPeerConnectionFactory()
        let config = RTCConfiguration()
        config.sdpSemantics = .unifiedPlan
        config.continualGatheringPolicy = .gatherOnce
        config.iceTransportPolicy = ice.relayOnly ? .relay : .all
        config.iceServers = ice.servers.map {
            RTCIceServer(urlStrings: $0.urls, username: $0.username, credential: $0.credential)
        }
        let none = RTCMediaConstraints(mandatoryConstraints: nil, optionalConstraints: nil)
        guard let pc = factory.peerConnection(with: config, constraints: none, certificateVerifier: RelayTrust.shared, delegate: observer)
        else { return nil }
        self.ice = ice
        // 降噪会把测试用的纯音当噪声滤掉。
        let raw = ["googEchoCancellation", "googNoiseSuppression", "googAutoGainControl", "googHighpassFilter"]
        let source = factory.audioSource(with: device == nil ? none : RTCMediaConstraints(
            mandatoryConstraints: Dictionary(uniqueKeysWithValues: raw.map { ($0, "false") }), optionalConstraints: nil))
        track = factory.audioTrack(with: source, trackId: "microphone")
        track.isEnabled = microphone
        pc.add(track, streamIds: ["parley"])
        self.pc = pc
        socket = Self.session.webSocketTask(with: ticket.url)
        (events, out) = AsyncStream.makeStream()

        let token = ticket.token
        tasks = [
            Task { [weak self] in
                guard (try? await Task.sleep(for: .seconds(20))) != nil else { return }
                self?.finish(nil)
            },
            Task { [weak self, states = observer.states] in
                for await state in states { self?.changed(state) }
            },
            Task { [weak self] in
                do { try await self?.negotiate(token: token) } catch { self?.finish(nil) }
            },
        ]
    }

    func setMicrophone(_ on: Bool) { if !finished { track.isEnabled = on } }

    func close() { finish(.left) }

    func inbound() async -> Inbound {
        guard !finished else { return Inbound() }
        return await withCheckedContinuation { done in
            pc.statistics { done.resume(returning: Inbound($0)) }
        }
    }

    private func changed(_ state: RTCPeerConnectionState) {
        guard !finished else { return }
        switch state {
        case .connected:
            tasks[0].cancel()
            grace?.cancel()
            out.yield(.connected)
        case .failed, .closed: finish(nil)
        case .disconnected:
            grace?.cancel()
            grace = Task { [weak self] in
                guard (try? await Task.sleep(for: .seconds(3))) != nil else { return }
                self?.finish(nil)
            }
        default: break
        }
    }

    /// v1 不做 trickle：先收集完候选，再连信令，票在路上的时间最短。
    private func negotiate(token: String) async throws {
        let audioOnly = RTCMediaConstraints(mandatoryConstraints: nil, optionalConstraints: nil)
        await RelayTrust.shared.prepare(ice)
        try await pc.setLocalDescription(try await pc.offer(for: audioOnly))
        if pc.iceGatheringState != .complete { await observer.candidates() }
        try Task.checkCancellation()
        guard let sdp = pc.localDescription?.sdp else { throw URLError(.cannotConnectToHost) }
        socket.resume()
        try await socket.send(.string(SignalMessage.offer(token: token, sdp: sdp)))
        while !finished {
            let data = switch try await socket.receive() {
            case let .string(text): Data(text.utf8)
            case let .data(data): data
            @unknown default: throw URLError(.cannotParseResponse)
            }
            guard !finished else { return }
            switch try SignalMessage(data) {
            case let .leave(reason): finish(reason)
            case let .permissions(microphone): out.yield(.permission(microphone))
            case let .answer(sdp, microphone):
                out.yield(.permission(microphone))
                try await pc.setRemoteDescription(RTCSessionDescription(type: .answer, sdp: sdp))
            }
        }
    }

    private func finish(_ reason: VoiceEnd?) {
        guard !finished else { return }
        finished = true
        track.isEnabled = false
        tasks.forEach { $0.cancel() }
        grace?.cancel()
        socket.cancel(with: .normalClosure, reason: nil)
        out.yield(.finished(reason))
        out.finish()
        nonisolated(unsafe) let pc = pc
        voiceQueue.async { pc.close() }
    }

    /// 只给测试用：模拟信令断开。
    func cutSignal() { socket.cancel(with: .abnormalClosure, reason: nil) }
}

extension Inbound {
    init(_ report: RTCStatisticsReport) {
        self.init()
        let all = report.statistics
        for item in all.values {
            if item.type == "inbound-rtp", item.values["kind"] as? String == "audio" {
                packets = (item.values["packetsReceived"] as? NSNumber)?.intValue ?? 0
                level = (item.values["audioLevel"] as? NSNumber)?.doubleValue ?? 0
                codec = (item.values["codecId"] as? String).flatMap { all[$0]?.values["mimeType"] as? String } ?? ""
            }
            if item.type == "transport", let pair = (item.values["selectedCandidatePairId"] as? String).flatMap({ all[$0] }) {
                path = (pair.values["localCandidateId"] as? String).flatMap { all[$0]?.values["candidateType"] as? String } ?? ""
            }
        }
    }
}

/// 回调来自 WebRTC 的线程。用流转到主线程，保住先后顺序。
final class PeerObserver: NSObject, RTCPeerConnectionDelegate {
    let states: AsyncStream<RTCPeerConnectionState>
    private let gathered: AsyncStream<Gathered>
    private let state: AsyncStream<RTCPeerConnectionState>.Continuation
    private let gather: AsyncStream<Gathered>.Continuation

    private enum Gathered { case relay, enough }

    override init() {
        (states, state) = AsyncStream.makeStream()
        (gathered, gather) = AsyncStream.makeStream()
    }

    deinit {
        state.finish()
        gather.finish()
    }

    /// 等到收集完。手机上常有走不通的网卡（VPN、虚拟网卡），要等几十秒才算失败，
    /// 所以有了中继地址就只再等一小会儿，一直没有也最多等 3 秒。
    @MainActor func candidates() async {
        let late = enough(after: .seconds(3))
        var soon: Task<Void, Never>?
        for await event in gathered {
            if event == .enough { break }
            soon = soon ?? enough(after: .milliseconds(200))
        }
        late.cancel()
        soon?.cancel()
    }

    private func enough(after time: Duration) -> Task<Void, Never> {
        Task { [gather] in if (try? await Task.sleep(for: time)) != nil { gather.yield(.enough) } }
    }

    func peerConnection(_ peerConnection: RTCPeerConnection, didChange newState: RTCPeerConnectionState) { state.yield(newState) }
    func peerConnection(_ peerConnection: RTCPeerConnection, didChange newState: RTCIceGatheringState) {
        if newState == .complete { gather.yield(.enough) }
    }

    func peerConnection(_ peerConnection: RTCPeerConnection, didChange stateChanged: RTCSignalingState) {}
    func peerConnection(_ peerConnection: RTCPeerConnection, didAdd stream: RTCMediaStream) {}
    func peerConnection(_ peerConnection: RTCPeerConnection, didRemove stream: RTCMediaStream) {}
    func peerConnectionShouldNegotiate(_ peerConnection: RTCPeerConnection) {}
    func peerConnection(_ peerConnection: RTCPeerConnection, didChange newState: RTCIceConnectionState) {}
    func peerConnection(_ peerConnection: RTCPeerConnection, didGenerate candidate: RTCIceCandidate) {
        if candidate.sdp.contains(" typ relay") { gather.yield(.relay) }
    }
    func peerConnection(_ peerConnection: RTCPeerConnection, didRemove candidates: [RTCIceCandidate]) {}
    func peerConnection(_ peerConnection: RTCPeerConnection, didOpen dataChannel: RTCDataChannel) {}
}
