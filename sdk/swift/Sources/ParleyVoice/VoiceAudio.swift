import AVFAudio
@preconcurrency import WebRTC

enum AudioEvent: Sendable, Equatable {
    /// 来电、闹钟等占用了声音。
    case interrupted(Bool)
    case speaker(Bool)
    /// 系统的音频服务重启，旧的音频单元已经失效。
    case reset
}

@MainActor protocol VoiceAudio: AnyObject {
    var onEvent: @MainActor (AudioEvent) -> Void { get set }
    func requestPermission() async -> Bool
    func activate() async throws
    func deactivate()
    func setSpeaker(_ on: Bool)
}

/// 系统音频会话。一律经过 RTCAudioSession，和 WebRTC 自己的激活计数配平。
@MainActor final class DeviceAudio: VoiceAudio {
    var onEvent: @MainActor (AudioEvent) -> Void = { _ in }
    private var active = false
    private let observer = AudioObserver()
    private var watch: Task<Void, Never>?

    init() {
        watch = Task { [weak self, events = observer.events] in
            for await event in events {
                guard let self else { return }
                if active { onEvent(event) }
            }
        }
    }

    deinit { watch?.cancel() }

    func requestPermission() async -> Bool { await AVAudioApplication.requestRecordPermission() }

    func activate() async throws {
        guard !active else { return }
        active = true
        RTCAudioSession.sharedInstance().add(observer)
        do {
            try await withCheckedThrowingContinuation { (done: CheckedContinuation<Void, any Error>) in
                voiceQueue.async {
                    done.resume(with: Result {
                        let config = RTCAudioSessionConfiguration.webRTC()
                        config.category = AVAudioSession.Category.playAndRecord.rawValue
                        config.mode = AVAudioSession.Mode.voiceChat.rawValue
                        config.categoryOptions = [.allowBluetoothHFP]
                        // WebRTC 开始放音时会再套一遍这份配置，两边要一致。
                        RTCAudioSessionConfiguration.setWebRTC(config)
                        try Self.configure {
                            // 采样率之类只是期望值，设不上照样能通话。激活单独做，失败就等于没激活，计数不会乱。
                            $0.ignoresPreferredAttributeConfigurationErrors = true
                            try $0.setConfiguration(config)
                            try $0.setActive(true)
                        }
                    })
                }
            }
        } catch {
            if active { stopWatching() }
            throw error
        }
    }

    /// 排在 pc.close() 后面，先停采集再交还会话，被打断的音乐才能接着放。
    func deactivate() {
        guard active else { return }
        stopWatching()
        voiceQueue.async { try? Self.configure { try $0.setActive(false) } }
    }

    func setSpeaker(_ on: Bool) {
        guard active else { return }
        voiceQueue.async { try? Self.configure { try $0.overrideOutputAudioPort(on ? .speaker : .none) } }
    }

    private func stopWatching() {
        active = false
        RTCAudioSession.sharedInstance().remove(observer)
    }

    private nonisolated static func configure(_ change: (RTCAudioSession) throws -> Void) throws {
        let session = RTCAudioSession.sharedInstance()
        session.lockForConfiguration()
        defer { session.unlockForConfiguration() }
        try change(session)
    }
}

private final class AudioObserver: NSObject, RTCAudioSessionDelegate {
    let events: AsyncStream<AudioEvent>
    private let out: AsyncStream<AudioEvent>.Continuation

    override init() { (events, out) = AsyncStream.makeStream() }
    deinit { out.finish() }

    func audioSessionDidBeginInterruption(_ session: RTCAudioSession) { out.yield(.interrupted(true)) }
    func audioSessionDidEndInterruption(_ session: RTCAudioSession, shouldResumeSession: Bool) { out.yield(.interrupted(false)) }
    func audioSessionMediaServerReset(_ session: RTCAudioSession) { out.yield(.reset) }
    func audioSessionDidChangeRoute(_ session: RTCAudioSession, reason: AVAudioSession.RouteChangeReason,
                                    previousRoute: AVAudioSessionRouteDescription) {
        out.yield(.speaker(session.currentRoute.outputs.contains { $0.portType == .builtInSpeaker }))
    }
}
