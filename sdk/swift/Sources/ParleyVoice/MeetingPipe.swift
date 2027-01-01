import Foundation
@preconcurrency import WebRTC

/// 每次发布或订阅单独协商一个单向 PeerConnection。
@MainActor final class MeetingPipe {
    let id = UUID().uuidString.lowercased()
    let source: MeetingSource
    let remoteID: String?
    var layer: MeetingVideoLayer?
    /// 这条连接传的是谁的声音或画面。
    var sid: String?
    let observer = PeerObserver()
    private let ice: VoiceICE
    let pc: RTCPeerConnection
    let capture = MeetingCapture()
    var local: RTCMediaStreamTrack?
    var offer: Task<Void, Never>?
    var monitor: Task<Void, Never>?
    var timeout: Task<Void, Never>?
    var signaled = false
    var answered = false
    var connectedAt: ContinuousClock.Instant?
    let started = ContinuousClock.now
    var adaptation: Task<Void, Never>?
    var diagnostic: Task<Void, Never>?

    init(source: MeetingSource, remoteID: String?, factory: RTCPeerConnectionFactory, ice: VoiceICE) throws {
        self.source = source
        self.remoteID = remoteID
        self.ice = ice
        let config = RTCConfiguration()
        config.sdpSemantics = .unifiedPlan
        config.continualGatheringPolicy = .gatherOnce
        config.iceTransportPolicy = ice.relayOnly ? .relay : .all
        config.iceServers = ice.servers.map { RTCIceServer(urlStrings: $0.urls, username: $0.username, credential: $0.credential) }
        guard let pc = factory.peerConnection(with: config, constraints: Self.none,
                                              certificateVerifier: RelayTrust.shared, delegate: observer) else { throw MeetingError.unavailable }
        self.pc = pc
    }

    static var none: RTCMediaConstraints { RTCMediaConstraints(mandatoryConstraints: nil, optionalConstraints: nil) }

    func prepare(videoLayers: Bool) throws {
        let options = RTCRtpTransceiverInit()
        let transceiver: RTCRtpTransceiver?
        let audio = source == .microphone
        if let local {
            options.direction = .sendOnly
            if videoLayers && !audio {
                let low = RTCRtpEncodingParameters(), high = RTCRtpEncodingParameters()
                low.rid = "low"; low.isActive = true; low.scaleResolutionDownBy = 2
                // 内置 VP8 要求各层最大帧率相同，否则两层都无法启动编码。
                low.maxBitrateBps = 100_000
                high.rid = "high"; high.isActive = true; high.scaleResolutionDownBy = 1
                options.sendEncodings = [low, high]
            }
            transceiver = pc.addTransceiver(with: local, init: options)
        } else {
            guard remoteID != nil else { throw MeetingError.unavailable }
            options.direction = .recvOnly
            transceiver = pc.addTransceiver(of: audio ? .audio : .video, init: options)
        }
        guard transceiver != nil else { throw MeetingError.unavailable }
    }

    func localSDP() async throws -> String {
        await RelayTrust.shared.prepare(ice)
        try await pc.setLocalDescription(try await pc.offer(for: Self.none))
        if pc.iceGatheringState != .complete { await observer.candidates() }
        try Task.checkCancellation()
        guard let sdp = pc.localDescription?.sdp else { throw MeetingError.unavailable }
        return sdp
    }

    func videoReception() async -> VideoReception? {
        await withCheckedContinuation { result in
            pc.statistics { report in
                guard let row = report.statistics.values.first(where: { $0.type == "inbound-rtp" && $0.values["framesDecoded"] != nil }),
                      let packets = row.values["packetsReceived"] as? NSNumber, let frames = row.values["framesDecoded"] as? NSNumber,
                      let lost = row.values["packetsLost"] as? NSNumber else { result.resume(returning: nil); return }
                result.resume(returning: .init(packets: packets.int64Value, lost: lost.int64Value, frames: frames.int64Value,
                                               freezes: (row.values["freezeCount"] as? NSNumber)?.int64Value ?? 0, ssrc: row.id,
                                               freezeDuration: (row.values["totalFreezesDuration"] as? NSNumber)?.doubleValue ?? 0))
            }
        }
    }

    /// WebRTC 自己量的音量，0 到 1。发送端看采集，接收端看解码。
    func audioLevel() async -> Double {
        await withCheckedContinuation { result in
            pc.statistics { report in
                let row = report.statistics.values.first {
                    ($0.type == "inbound-rtp" || $0.type == "media-source") && $0.values["kind"] as? String == "audio"
                }
                result.resume(returning: (row?.values["audioLevel"] as? NSNumber)?.doubleValue ?? 0)
            }
        }
    }

    func receivedPath() async -> String? {
        let audio = source == .microphone
        return await withCheckedContinuation { result in
            pc.statistics { report in
                let stats = report.statistics
                let decoded = stats.values.contains { row in
                    guard row.type == "inbound-rtp" else { return false }
                    if audio {
                        guard let total = row.values["totalSamplesReceived"] as? NSNumber,
                              let concealed = row.values["concealedSamples"] as? NSNumber else { return false }
                        return total.int64Value > concealed.int64Value
                    }
                    return ((row.values["framesDecoded"] as? NSNumber)?.int64Value ?? 0) > 0
                }
                guard decoded else { result.resume(returning: nil); return }
                let pair = (stats.values.first { $0.type == "transport" }?.values["selectedCandidatePairId"] as? String).flatMap { stats[$0] }
                let kinds = ["localCandidateId", "remoteCandidateId"].compactMap { key in
                    (pair?.values[key] as? String).flatMap { stats[$0]?.values["candidateType"] as? String }
                }
                result.resume(returning: kinds.contains("relay") ? "relay" : (kinds.count == 2 ? "direct" : "unknown"))
            }
        }
    }

    func close() {
        adaptation?.cancel()
        diagnostic?.cancel()
        timeout?.cancel(); monitor?.cancel(); offer?.cancel()
        local?.isEnabled = false
        local = nil
        capture.stop()
        nonisolated(unsafe) let pc = pc
        voiceQueue.async { pc.close() }
    }
}
