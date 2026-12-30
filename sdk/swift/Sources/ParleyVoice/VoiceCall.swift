import Foundation
import Observation

/// 一场双人语音。界面只读这里的状态，不碰 WebRTC。
///
/// ``join(microphone:)`` 之后必须调用 ``leave()``（或走到终态），否则连接和麦克风一直占着。
@MainActor @Observable
public final class VoiceCall {
    public enum Phase: Sendable, Equatable {
        case idle
        /// 等主持人放行，没有占用麦克风。
        case waiting
        case connecting
        /// 媒体链路已通。听没听到对方看 ``hearing``。
        case connected
        case reconnecting
        case ended(VoiceEnd)
    }

    public private(set) var phase = Phase.idle
    /// 主持人是否允许开麦。个人或全场禁麦任一生效就是 false。
    public private(set) var microphoneAllowed = true
    public private(set) var microphoneOn = false
    /// 最近一秒确实收到了对方的音频包。对方没进来、断线或被禁麦时是 false。
    public private(set) var hearing = false
    public private(set) var remoteSpeaking = false
    public private(set) var speakerOn = false
    /// 声音被来电等占用，连接还在。
    public private(set) var interrupted = false
    public private(set) var connectedAt: Date?

    typealias MakeLink = @MainActor (VoiceTicket, _ microphone: Bool) -> (any VoiceLink)?

    @ObservationIgnored private let tickets: TicketSource
    @ObservationIgnored private let audio: any VoiceAudio
    @ObservationIgnored private let makeLink: MakeLink
    @ObservationIgnored private let pause: @Sendable (Duration) async throws -> Void
    @ObservationIgnored private var task: Task<Void, Never>?
    @ObservationIgnored private(set) var link: (any VoiceLink)?
    @ObservationIgnored private var speakerWanted = false

    public convenience init(tickets: TicketSource, ice: VoiceICE = VoiceICE()) {
        self.init(tickets: tickets, audio: DeviceAudio(),
                  makeLink: { WebRTCLink(ticket: $0, microphone: $1, ice: ice) },
                  pause: { try await Task.sleep(for: $0) })
    }

    init(tickets: TicketSource, audio: any VoiceAudio, makeLink: @escaping MakeLink,
         pause: @escaping @Sendable (Duration) async throws -> Void) {
        self.tickets = tickets
        self.audio = audio
        self.makeLink = makeLink
        self.pause = pause
        audio.onEvent = { [weak self] in self?.handle($0) }
    }

    /// 本人点了入会才调用。会请求麦克风权限；等候过的话，进去后麦克风是关的。
    public func join(microphone: Bool = true) {
        switch phase {
        case .idle, .ended: break
        default: return
        }
        phase = .connecting
        microphoneAllowed = true
        microphoneOn = microphone
        connectedAt = nil
        task = Task { await run() }
    }

    /// 立即关麦、断开并交还音频会话。任何时候都能调，重复调用无害。
    public func leave() {
        switch phase {
        case .idle, .ended: return
        default: end(.left)
        }
    }

    /// 返回麦克风实际是否打开。禁麦时开不了；解禁后也要本人再调一次。
    @discardableResult
    public func setMicrophone(_ on: Bool) -> Bool {
        switch phase {
        case .connecting, .connected, .reconnecting: microphoneOn = on && microphoneAllowed
        case .idle, .waiting, .ended: microphoneOn = false
        }
        link?.setMicrophone(microphoneOn)
        return microphoneOn
    }

    /// ``speakerOn`` 以系统报告的实际出口为准，不在这里先改。
    public func setSpeaker(_ on: Bool) {
        speakerWanted = on
        audio.setSpeaker(on)
    }

    private func handle(_ event: AudioEvent) {
        switch event {
        case let .interrupted(now): interrupted = now
        case let .speaker(on): speakerOn = on
        case .reset: link?.close() // run() 会按断线处理，换一条连接
        }
    }

    private func end(_ reason: VoiceEnd) {
        task?.cancel()
        task = nil
        release()
        phase = .ended(reason)
    }

    private func release() {
        microphoneOn = false
        link?.close()
        link = nil
        silence()
        audio.deactivate()
        interrupted = false
        speakerOn = false
        speakerWanted = false
    }

    private func silence() {
        hearing = false
        remoteSpeaking = false
    }

    /// 每次故障最多重试 6 次、90 秒。连上不足 10 秒又断，算同一次故障。
    private struct Budget {
        var tries = 0
        let since = ContinuousClock.now

        mutating func next() -> Duration? {
            guard tries < 6, since.duration(to: .now) < .seconds(90) else { return nil }
            defer { tries += 1 }
            return .seconds(min(5, 0.3 * Double(1 << tries)) * .random(in: 0.8...1.2))
        }
    }

    /// 只有本人离开或走到终态才取消这个任务，所以每次 await 之后查一次取消就够了。
    private func run() async {
        guard await audio.requestPermission() else {
            if !Task.isCancelled { end(.microphoneDenied) }
            return
        }
        var budget = Budget()
        var delay = Duration.zero
        while !Task.isCancelled {
            if delay > .zero { try? await pause(delay) }
            guard !Task.isCancelled else { return }

            let answer: TicketAnswer?
            do {
                answer = try await tickets.fetch()
            } catch let refusal as TicketRefusal {
                if !Task.isCancelled { end(refusal.end) }
                return
            } catch { answer = nil }
            guard !Task.isCancelled else { return }

            switch answer {
            case .waiting:
                if phase != .waiting { release() }
                phase = .waiting
                connectedAt = nil
                budget = Budget()
                delay = .seconds(5)
                continue
            case let .ticket(ticket):
                if phase == .waiting { phase = .connecting }
                do { try await audio.activate() } catch {
                    if !Task.isCancelled { end(.audioUnavailable) }
                    return
                }
                guard !Task.isCancelled else { return }
                let (reason, stable) = await follow(ticket)
                guard !Task.isCancelled else { return }
                if let reason { end(reason); return }
                if stable { budget = Budget() }
                if phase == .connected { phase = .reconnecting }
            case .syncing, nil: break
            }
            guard let next = budget.next() else { end(.disconnected); return }
            delay = next
        }
    }

    /// 跟完一条连接。空的原因表示网络断了。
    private func follow(_ ticket: VoiceTicket) async -> (reason: VoiceEnd?, stable: Bool) {
        guard let link = makeLink(ticket, microphoneOn) else { return (nil, false) }
        self.link = link
        var up: ContinuousClock.Instant?
        let meter = Task { await measure(link) }
        defer {
            meter.cancel()
            if self.link === link {
                self.link = nil
                silence()
            }
        }
        for await event in link.events {
            guard !Task.isCancelled else { return (nil, false) }
            switch event {
            case let .permission(allowed):
                microphoneAllowed = allowed
                if !allowed { setMicrophone(false) }
            case .connected:
                up = up ?? .now
                connectedAt = connectedAt ?? .now
                phase = .connected
                // WebRTC 启动音频单元时会重设会话，出口要再指定一次。
                if speakerWanted { audio.setSpeaker(true) }
            case let .finished(reason):
                let stable = up.map { $0.duration(to: .now) >= .seconds(10) } ?? false
                return (reason == .left ? nil : reason, stable)
            }
        }
        return (nil, false)
    }

    private func measure(_ link: any VoiceLink) async {
        var last: Int?
        while (try? await Task.sleep(for: .seconds(1))) != nil {
            let now = await link.inbound()
            guard !Task.isCancelled, self.link === link else { return }
            hearing = now.packets > (last ?? 0)
            remoteSpeaking = hearing && now.level > 0.02
            last = now.packets
        }
    }
}

private extension TicketRefusal {
    var end: VoiceEnd {
        switch self {
        case .unauthorized: .unauthorized
        case .removed: .removed
        case .ended: .ended
        }
    }
}
