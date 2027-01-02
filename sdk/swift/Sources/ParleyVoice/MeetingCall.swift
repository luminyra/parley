import Foundation
@preconcurrency import WebRTC

/// 受管多人会议。所有通知和公开操作都在主线程。每次 connect 均领取一张新票。
@MainActor public final class MeetingCall {
    public private(set) var identity: String?
    public private(set) var connectionID: String?
    public private(set) var participants: [MeetingParticipant] = []
    public private(set) var remoteTracks: [String: RTCMediaStreamTrack] = [:]
    public private(set) var localTracks: [MeetingSource: RTCMediaStreamTrack] = [:]
    /// 正在说话的人的 sid，含自己。设置 onSpeaking 之后才开始测量。
    public private(set) var speaking: Set<String> = []
    /// 全量快照；重复 state 是正常情况，subscribe 会去重。
    public var onParticipants: ([MeetingParticipant]) -> Void = { _ in }
    public var onRemoteTrack: (String, RTCMediaStreamTrack?) -> Void = { _, _ in }
    public var onLocalTrack: (MeetingSource, RTCMediaStreamTrack?) -> Void = { _, _ in }
    /// id 为远端轨 ID 或本地 source。本次协商失败不影响其它轨。
    public var onTrackError: (String, String) -> Void = { _, _ in }
    public var onEnded: (String) -> Void = { _ in }
    /// 系统中断本地摄像头时为 true，中断结束为 false。轨仍保持发布，是否撤销由宿主决定。
    public var onCameraInterrupted: (Bool) -> Void = { _ in }
    /// 本地摄像头已开始采集，并且系统允许它在多任务时继续使用。没有摄像头时为 false。
    public var cameraWorksInBackground: Bool {
        pipes.values.contains { $0.remoteID == nil && $0.source == .camera && $0.capture.cameraWorksInBackground }
    }
    /// 仅在变化时通知。停顿约 0.7 秒才算说完；关麦、断线和离会立即移除。
    public var onSpeaking: (Set<String>) -> Void = { _ in } { didSet { wantsSpeaking = true; listenToSpeakers() } }

    private let tickets: MeetingTicketSource
    private let ice: VoiceICE
    private let makePipe: @MainActor (MeetingSource, String?, RTCPeerConnectionFactory, VoiceICE) throws -> MeetingPipe
    private let factory = RTCPeerConnectionFactory(encoderFactory: RTCDefaultVideoEncoderFactory(), decoderFactory: RTCDefaultVideoDecoderFactory())
    private let audio: any VoiceAudio
    private let session: URLSession
    private var epoch: UUID?
    private var socket: URLSessionWebSocketTask?
    private var output: AsyncStream<String>.Continuation?
    private var receptionReports = false
    private var videoLayers = false
    private var tasks: [Task<Void, Never>] = []
    private var pipes: [String: MeetingPipe] = [:]
    private var queued: [String] = []
    private var remoteSources: [String: MeetingParticipant.Track] = [:]
    public private(set) var receivingLayers: [String: MeetingVideoLayer] = [:]
    private var automaticLayers: [String: AutomaticVideoLayer] = [:]
    private var preferredLayers: [String: MeetingVideoLayer] = [:]
    private var selected: Set<String> = []
    private var retries: [String: Int] = [:]
    private var backoff: [String: Task<Void, Never>] = [:]
    private var resumeIdentity: String?
    private var lastPong = ContinuousClock.now
    private var wantsSpeaking = false
    private var levels = SpeakerLevels()
    private var hearing: Task<Void, Never>?

    public convenience init(tickets: MeetingTicketSource, ice: VoiceICE = .init()) {
        self.init(tickets: tickets, ice: ice, audio: DeviceAudio())
    }

    init(tickets: MeetingTicketSource, ice: VoiceICE, audio: any VoiceAudio,
         makePipe: @escaping @MainActor (MeetingSource, String?, RTCPeerConnectionFactory, VoiceICE) throws -> MeetingPipe = MeetingPipe.init) {
        self.makePipe = makePipe
        self.audio = audio
        self.tickets = tickets
        self.ice = ice
        session = URLSession(configuration: .ephemeral, delegate: RedirectBlocker(), delegateQueue: nil)
        audio.onEvent = { [weak self] event in
            switch event {
            case .reset, .interrupted(true): self?.finish("audio_interrupted", keepSelection: true)
            default: break
            }
        }
    }

    private final class RedirectBlocker: NSObject, URLSessionTaskDelegate {
        func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                        newRequest request: URLRequest) async -> URLRequest? { nil }
    }

    /// 返回时已收到节点 joined。任何重连都重新调用此方法，不会自动启用采集。
    public func connect() async throws {
        guard epoch == nil else { throw MeetingError.unavailable }
        let generation = UUID()
        epoch = generation
        do {
            let ticket = try await tickets.fetch()
            try Task.checkCancellation()
            guard epoch == generation else { throw CancellationError() }
            let socket = session.webSocketTask(with: ticket.url)
            socket.maximumMessageSize = 1 << 20
            self.socket = socket
            socket.resume()
            let timer = Task {
                guard (try? await Task.sleep(for: .seconds(10))) != nil else { return }
                socket.cancel(with: .goingAway, reason: nil)
            }
            defer { timer.cancel() }
            let hello = try await withTaskCancellationHandler {
                try await MeetingSignal.write(["type": "join", "token": ticket.token], to: socket)
                return try await MeetingSignal.read(socket)
            } onCancel: { socket.cancel(with: .goingAway, reason: nil) }
            guard epoch == generation, hello.type == "joined", let identity = hello.identity, !identity.isEmpty,
                  let sid = hello.sid, !sid.isEmpty else { throw MeetingError.invalidSignal }
            timer.cancel()
            try await audio.activate()
            try Task.checkCancellation()
            guard epoch == generation else { throw CancellationError() }
            if resumeIdentity != identity { selected.removeAll(); preferredLayers.removeAll(); resumeIdentity = nil }
            self.identity = identity
            connectionID = sid
            receptionReports = hello.receptionReports == true
            videoLayers = hello.videoLayers == true
            listen(socket, generation: generation)
        } catch {
            if epoch == generation { finish("join_failed", keepSelection: error is URLError && resumeIdentity != nil) }
            throw error
        }
    }

    private func listen(_ socket: URLSessionWebSocketTask, generation: UUID) {
        let (stream, out) = AsyncStream<String>.makeStream(bufferingPolicy: .bufferingOldest(256))
        output = out
        lastPong = .now
        tasks = [
            Task { [weak self] in
                do {
                    for await message in stream {
                        try Task.checkCancellation()
                        try await socket.send(.string(message))
                    }
                } catch { if self?.epoch == generation { self?.finish("transport_failed", keepSelection: true) } }
            },
            Task { [weak self] in
                do {
                    while !Task.isCancelled {
                        let message = try await MeetingSignal.read(socket)
                        guard let self, epoch == generation else { return }
                        try await receive(message)
                    }
                } catch { if self?.epoch == generation { self?.finish("transport_failed", keepSelection: true) } }
            },
            Task { [weak self] in
                while (try? await Task.sleep(for: .seconds(20))) != nil {
                    guard let self, epoch == generation else { return }
                    if lastPong.duration(to: .now) > .seconds(60) { finish("transport_failed", keepSelection: true); return }
                    send(["type": "ping"])
                }
            },
        ]
    }

    private func send(_ message: some Encodable, optional: Bool = false) {
        guard let output, let data = try? JSONEncoder().encode(message) else { return }
        if case .dropped = output.yield(String(decoding: data, as: UTF8.self)), !optional { finish("transport_failed", keepSelection: true) }
    }

    private func receive(_ message: MeetingSignal) async throws {
        switch message.type {
        case "pong": lastPong = .now
        case "leave": finish(message.reason ?? "ended")
        case "state":
            guard let list = message.participants else { throw MeetingError.invalidSignal }
            participants = list
            remoteSources.removeAll(keepingCapacity: true)
            for member in list where member.sid != connectionID {
                for track in member.tracks { remoteSources[track.id] = track }
            }
            for id in retries.keys where remoteSources[id] == nil { clearRetry(id) }
            selected = selected.filter { remoteSources[$0] != nil }
            automaticLayers = automaticLayers.filter { remoteSources[$0.key]?.layers.count == 2 }
            preferredLayers = preferredLayers.filter { remoteSources[$0.key] != nil }
            queued.removeAll { remoteSources[$0] == nil }
            if resumeIdentity != nil {
                resumeIdentity = nil
                queued.append(contentsOf: selected.sorted())
            }
            for pipe in Array(pipes.values) where pipe.remoteID.map({ remoteSources[$0] == nil }) == true { drop(pipe, notify: true) }
            for pipe in Array(pipes.values) {
                guard let id = pipe.remoteID else { continue }
                if pipe.layer != requestedLayer(id) { replaceSubscription(pipe, id: id) }
                else if pipe.answered { startAdaptation(pipe, id: id) }
            }
            pump()
            onParticipants(list)
        case "drop", "error":
            guard let id = message.id, let pipe = pipes[id] else { return }
            if message.type == "error", let reason = message.reason {
                fail(pipe, reason, notify: false)
                return
            }
            drop(pipe, notify: false)
            if message.type == "error" { onTrackError(pipe.remoteID ?? pipe.source.rawValue, message.reason ?? "unavailable") }
            pump()
        case "answer":
            guard let id = message.id, let pipe = pipes[id], pipe.signaled, !pipe.answered, let sdp = message.sdp else { return }
            do {
                try await pipe.pc.setRemoteDescription(RTCSessionDescription(type: .answer, sdp: sdp))
                guard pipes[id] === pipe else { return }
                pipe.answered = true
                if let trackID = pipe.remoteID, let track = pipe.pc.transceivers.first?.receiver.track {
                    receivingLayers[trackID] = message.layer.flatMap(MeetingVideoLayer.init(rawValue:)) ?? pipe.layer
                    remoteTracks[trackID] = track
                    startAdaptation(pipe, id: trackID)
                    if receptionReports { observeFirst(pipe) }
                    onRemoteTrack(trackID, track)
                } else if let track = pipe.local {
                    localTracks[pipe.source] = track
                    onLocalTrack(pipe.source, track)
                } else { throw MeetingError.invalidSignal }
                listenToSpeakers()
            } catch { fail(pipe, "negotiation_failed") }
            pump()
        default: throw MeetingError.invalidSignal
        }
    }

    /// 用户主动点击发布时才申请设备权限。屏幕可传广播扩展接收器，默认采集当前 App。
    /// 提供接收器时，成功返回表示已可打开系统广播选择器。媒体协商仍异步完成。
    public func publish(_ source: MeetingSource, broadcast: MeetingBroadcastReceiver? = nil) throws {
        guard identity != nil else { throw MeetingError.notJoined }
        guard broadcast == nil || source == .screen else { throw MeetingError.unavailable }
        if let current = pipes.values.first(where: { $0.remoteID == nil && $0.source == source }) {
            guard current.capture.usesReceiver(broadcast) else { throw MeetingError.unavailable }
            return
        }
        let pipe = try open(source, remoteID: nil)
        let captureStopped: @MainActor @Sendable () -> Void = { [weak self, weak pipe] in
            if let pipe { self?.fail(pipe, "capture_stopped") }
        }
        let cameraInterrupted: @MainActor @Sendable (Bool) -> Void = { [weak self, weak pipe] interrupted in
            if let self, let pipe, pipes[pipe.id] === pipe { onCameraInterrupted(interrupted) }
        }
        if let broadcast {
            do {
                let video = factory.videoSource(forScreenCast: true)
                try pipe.capture.startBroadcast(video, receiver: broadcast, failed: captureStopped)
                pipe.local = factory.videoTrack(with: video, trackId: pipe.id)
            } catch {
                drop(pipe, notify: false)
                throw error
            }
        }
        pipe.offer = Task { [weak self] in
            guard !Task.isCancelled, let self, pipes[pipe.id] === pipe else { return }
            do {
                switch source {
                case .microphone:
                    guard await audio.requestPermission() else { throw MeetingError.permissionDenied }
                    guard pipes[pipe.id] === pipe else { return }
                    pipe.local = factory.audioTrack(with: factory.audioSource(with: MeetingPipe.none), trackId: pipe.id)
                case .camera, .screen:
                    if pipe.local != nil { break }
                    let video = factory.videoSource(forScreenCast: source == .screen)
                    if source == .camera { try await pipe.capture.startCamera(video, interrupted: cameraInterrupted) }
                    else { try await pipe.capture.startScreen(video, failed: captureStopped) }
                    guard pipes[pipe.id] === pipe else { return }
                    pipe.local = factory.videoTrack(with: video, trackId: pipe.id)
                }
                try await negotiate(pipe)
            } catch MeetingError.permissionDenied { fail(pipe, "permission_denied") }
            catch { fail(pipe, "capture_or_negotiation_failed") }
        }
    }

    public func unpublish(_ source: MeetingSource) {
        if let pipe = pipes.values.first(where: { $0.remoteID == nil && $0.source == source }) { drop(pipe, notify: true) }
    }

    /// 从最新快照按轨 ID 订阅。最多四条订阅并行协商，其余排队。
    public func subscribe(_ id: String) {
        guard remoteSources[id] != nil, backoff[id] == nil, retries[id, default: 0] <= Self.retryLimit,
              !queued.contains(id), !pipes.values.contains(where: { $0.remoteID == id }) else { return }
        selected.insert(id)
        queued.append(id)
        pump()
    }

    /// 仅替换指定轨的接收连接。未声明该层的旧发布端沿用默认视频流。
    public func subscribe(_ id: String, layer: MeetingVideoLayer?) {
        guard let track = remoteSources[id], track.source != .microphone else { return }
        let previous = requestedLayer(id)
        let modeChanged = preferredLayers[id] != layer
        preferredLayers[id] = layer
        if modeChanged { automaticLayers[id] = nil }
        if previous != requestedLayer(id) {
            clearRetry(id)
            if let pipe = pipes.values.first(where: { $0.remoteID == id }) { replaceSubscription(pipe, id: id); return }
        } else if modeChanged, let pipe = pipes.values.first(where: { $0.remoteID == id }) {
            pipe.adaptation?.cancel(); pipe.adaptation = nil
            if pipe.answered { startAdaptation(pipe, id: id) }
        }
        subscribe(id)
    }

    public func preferredVideoLayer(_ id: String) -> MeetingVideoLayer? { preferredLayers[id] }

    private func startAdaptation(_ pipe: MeetingPipe, id: String) {
        guard preferredLayers[id] == nil, remoteSources[id]?.layers.count == 2, pipe.layer != nil else {
            pipe.adaptation?.cancel(); pipe.adaptation = nil; return
        }
        guard pipe.adaptation == nil else { return }
        automaticLayers[id, default: .init()].resetWindows()
        pipe.adaptation = Task { [weak self, weak pipe] in
            var previous: VideoReception?
            var lastAt = ContinuousClock.now
            while (try? await Task.sleep(for: .seconds(1))) != nil, let pipe {
                let measured = await pipe.videoReception()
                let sample = pipe.connectedAt == nil ? nil : measured ?? VideoReception(packets: 0, lost: 0, frames: 0, freezes: 0, ssrc: "")
                let now = ContinuousClock.now
                if lastAt.duration(to: now) > .milliseconds(2500) { previous = nil }
                lastAt = now
                guard !Task.isCancelled, let self, pipes[pipe.id] === pipe, preferredLayers[id] == nil,
                      remoteSources[id]?.layers.count == 2 else { return }
                let changed = automaticLayers[id]?.observe(previous: previous, current: sample, screen: pipe.source == .screen) == true
                previous = sample
                if changed { replaceSubscription(pipe, id: id); return }
            }
        }
    }

    private func requestedLayer(_ id: String) -> MeetingVideoLayer? {
        let layer = preferredLayers[id] ?? automaticLayers[id]?.target ?? .high
        return remoteSources[id]?.layers.contains(layer) == true ? layer : nil
    }

    private func replaceSubscription(_ pipe: MeetingPipe, id: String, notify: Bool = true) {
        drop(pipe, notify: notify)
        // 撤销旧轨会同步通知宿主。回调内取消订阅时不再打开新轨。
        if selected.contains(id) { subscribe(id) }
    }

    private func fallBackFromProbe(_ id: String) -> Bool {
        selected.contains(id) && preferredLayers[id] == nil && remoteSources[id]?.layers.count == 2 && automaticLayers[id]?.failedProbe() == true
    }

    public func unsubscribe(_ id: String) {
        clearRetry(id)
        automaticLayers.removeValue(forKey: id)
        preferredLayers.removeValue(forKey: id)
        selected.remove(id)
        queued.removeAll { $0 == id }
        if let pipe = pipes.values.first(where: { $0.remoteID == id }) { drop(pipe, notify: true) }
        pump()
    }

    private func pump() {
        while !queued.isEmpty && pipes.values.filter({ $0.remoteID != nil && !$0.answered }).count < 4 {
            let id = queued.removeFirst()
            guard let track = remoteSources[id] else { continue }
            do {
                let pipe = try open(track.source, remoteID: id)
                pipe.layer = requestedLayer(id)
                pipe.offer = Task { [weak self] in
                    guard !Task.isCancelled, let self, pipes[pipe.id] === pipe else { return }
                    do { try await negotiate(pipe) } catch { fail(pipe, "negotiation_failed") }
                }
            } catch {
                if fallBackFromProbe(id) { queued.append(id) }
                else { onTrackError(id, "unavailable") }
            }
        }
    }

    private func open(_ source: MeetingSource, remoteID: String?) throws -> MeetingPipe {
        let pipe = try makePipe(source, remoteID, factory, ice)
        pipes[pipe.id] = pipe
        pipe.sid = remoteID.map { id in participants.first { $0.tracks.contains { $0.id == id } }?.sid } ?? connectionID
        pipe.monitor = Task { [weak self, weak pipe, states = pipe.observer.states] in
            for await state in states {
                guard let self, let pipe, pipes[pipe.id] === pipe else { return }
                switch state {
                case .connected:
                    pipe.connectedAt = pipe.connectedAt ?? .now
                    pipe.timeout?.cancel()
                case .disconnected:
                    resetAfterStableConnection(pipe)
                    silence(pipe)
                    pipe.timeout?.cancel()
                    pipe.timeout = Task { [weak self, weak pipe] in
                        guard (try? await Task.sleep(for: .seconds(8))) != nil, let pipe else { return }
                        self?.fail(pipe, "transport_failed")
                    }
                case .failed, .closed: fail(pipe, "transport_failed"); return
                default: break
                }
            }
        }
        return pipe
    }

    /// 一个任务轮流读所有麦克风，没有麦克风或没人要结果时不运行。
    private func listenToSpeakers() {
        guard wantsSpeaking, hearing == nil, pipes.values.contains(where: { $0.source == .microphone && $0.answered }) else { return }
        hearing = Task { [weak self] in
            while let wait = await self?.measureSpeakers() {
                guard (try? await Task.sleep(for: wait)) != nil else { return }
            }
        }
    }

    private func measureSpeakers() async -> Duration? {
        guard !Task.isCancelled else { return nil }
        let microphones = pipes.values.filter { $0.source == .microphone && $0.answered }
        guard !microphones.isEmpty else { hearing = nil; return nil }
        for pipe in microphones {
            let level = await pipe.audioLevel()
            guard !Task.isCancelled else { return nil }
            if pipes[pipe.id] === pipe, pipe.connectedAt != nil, let sid = pipe.sid { levels.hear(sid, level: level, at: .now) }
        }
        reportSpeakers()
        return SpeakerLevels.interval(microphones.count)
    }

    private func silence(_ pipe: MeetingPipe) {
        guard pipe.source == .microphone, let sid = pipe.sid else { return }
        levels.silence(sid)
        reportSpeakers()
    }

    private func reportSpeakers() {
        let now = levels.speaking
        guard now != speaking else { return }
        speaking = now
        onSpeaking(now)
    }

    private func observeFirst(_ pipe: MeetingPipe) {
        pipe.diagnostic = Task { [weak self, weak pipe] in
            while !Task.isCancelled, let pipe, pipe.started.duration(to: .now) < .seconds(30) {
                let path = await pipe.receivedPath()
                let elapsed = pipe.started.duration(to: .now)
                guard !Task.isCancelled, elapsed <= .seconds(30), self?.pipes[pipe.id] === pipe else { return }
                if let path {
                    let parts = elapsed.components
                    let ms = Int(parts.seconds * 1000 + parts.attoseconds / 1_000_000_000_000_000)
                    self?.send(FirstMediaMessage(id: pipe.id, first: .init(elapsedMs: ms, path: path)), optional: true)
                    return
                }
                try? await Task.sleep(for: .milliseconds(elapsed < .seconds(3) ? 200 : 1000))
            }
        }
    }

    private func negotiate(_ pipe: MeetingPipe) async throws {
        try Task.checkCancellation()
        guard pipes[pipe.id] === pipe else { throw CancellationError() }
        try pipe.prepare(videoLayers: videoLayers)
        pipe.timeout = Task { [weak self, weak pipe] in
            guard (try? await Task.sleep(for: .seconds(25))) != nil, let pipe else { return }
            self?.fail(pipe, "transport_timeout")
        }
        let sdp = try await pipe.localSDP()
        guard pipes[pipe.id] === pipe else { throw CancellationError() }
        var message = ["id": pipe.id, "sdp": sdp]
        if let id = pipe.remoteID { message["type"] = "subscribe"; message["track"] = id; message["layer"] = pipe.layer?.rawValue }
        else { message["type"] = "publish"; message["source"] = pipe.source.rawValue }
        pipe.signaled = true
        send(message)
    }

    private static let retryLimit = 3

    private func resetAfterStableConnection(_ pipe: MeetingPipe) {
        if let id = pipe.remoteID, let since = pipe.connectedAt, since.duration(to: .now) >= .seconds(10) {
            retries.removeValue(forKey: id)
        }
        pipe.connectedAt = nil
    }

    private func clearRetry(_ id: String) {
        backoff.removeValue(forKey: id)?.cancel()
        retries.removeValue(forKey: id)
    }

    private func fail(_ pipe: MeetingPipe, _ reason: String, notify: Bool = true) {
        guard pipes[pipe.id] === pipe else { return }
        if let id = pipe.remoteID, pipe.layer == .high, fallBackFromProbe(id) {
            replaceSubscription(pipe, id: id, notify: notify)
            return
        }
        resetAfterStableConnection(pipe)
        var scheduled = false
        if let id = pipe.remoteID, selected.contains(id), remoteSources[id] != nil,
           ["transport_failed", "transport_timeout", "connect_timeout", "busy"].contains(reason) {
            let attempt = retries[id, default: 0] + 1
            retries[id] = attempt
            if attempt <= Self.retryLimit {
                scheduled = true
                backoff[id] = Task { [weak self] in
                    guard (try? await Task.sleep(for: .milliseconds(500 << (attempt - 1)))) != nil,
                          let self else { return }
                    backoff.removeValue(forKey: id)
                    guard selected.contains(id), remoteSources[id] != nil else { return }
                    queued.append(id)
                    pump()
                }
            }
        }
        if !scheduled, let id = pipe.remoteID { retries[id] = Self.retryLimit + 1 }
        drop(pipe, notify: notify)
        if !scheduled { onTrackError(pipe.remoteID ?? pipe.source.rawValue, reason) }
        pump()
    }

    private func drop(_ pipe: MeetingPipe, notify: Bool) {
        guard pipes.removeValue(forKey: pipe.id) != nil else { return }
        if notify && pipe.signaled { send(["type": "drop", "id": pipe.id]) }
        pipe.close()
        if let id = pipe.remoteID {
            receivingLayers.removeValue(forKey: id)
            remoteTracks.removeValue(forKey: id)
            onRemoteTrack(id, nil)
        } else {
            localTracks.removeValue(forKey: pipe.source)
            onLocalTrack(pipe.source, nil)
        }
        silence(pipe)
    }

    public func setSpeaker(_ enabled: Bool) { audio.setSpeaker(enabled) }
    public func leave() { finish("left") }

    private func finish(_ reason: String, keepSelection: Bool = false) {
        automaticLayers.removeAll()
        if keepSelection { resumeIdentity = identity ?? resumeIdentity }
        else { selected.removeAll(); preferredLayers.removeAll(); resumeIdentity = nil }
        guard epoch != nil else { return }
        backoff.values.forEach { $0.cancel() }; backoff.removeAll(); retries.removeAll()
        remoteSources.removeAll()
        epoch = nil
        identity = nil; connectionID = nil; participants = []; queued = []
        output?.finish(); output = nil
        tasks.forEach { $0.cancel() }; tasks.removeAll()
        socket?.cancel(with: .normalClosure, reason: nil); socket = nil
        hearing?.cancel(); hearing = nil
        levels = SpeakerLevels(); reportSpeakers()
        for pipe in Array(pipes.values) { drop(pipe, notify: false) }
        audio.deactivate()
        onParticipants([])
        onEnded(reason)
    }

    isolated deinit {
        // 主动离会仍应由宿主触发；释放时避免触发宿主界面回调。
        onParticipants = { _ in }; onEnded = { _ in }
        onRemoteTrack = { _, _ in }; onLocalTrack = { _, _ in }
        levels = SpeakerLevels(); speaking = []
        finish("left")
        session.invalidateAndCancel()
    }
}
