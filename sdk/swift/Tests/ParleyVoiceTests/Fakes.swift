import Foundation
@testable import ParleyVoice

@MainActor final class FakeAudio: VoiceAudio {
    var onEvent: @MainActor (AudioEvent) -> Void = { _ in }
    var granted = true
    var failure: (any Error)?
    private(set) var active = false
    private(set) var activations = 0

    func requestPermission() async -> Bool { granted }
    func activate() async throws {
        if let failure { throw failure }
        if !active { activations += 1 }
        active = true
    }
    func deactivate() { active = false }
    func setSpeaker(_ on: Bool) { onEvent(.speaker(on)) }
}

@MainActor final class FakeLink: VoiceLink {
    let events: AsyncStream<LinkEvent>
    let send: AsyncStream<LinkEvent>.Continuation
    let token: String
    private(set) var microphone: Bool
    private(set) var closed = false
    var audio = Inbound()

    init(token: String, microphone: Bool) {
        self.token = token
        self.microphone = microphone
        (events, send) = AsyncStream.makeStream()
    }

    func setMicrophone(_ on: Bool) { microphone = on }
    func inbound() async -> Inbound { audio }
    func close() {
        closed = true
        send.yield(.finished(.left))
        send.finish()
    }
}

/// 按顺序答复领票，用完后一直重复最后一个。
actor Answers {
    private var list: [Result<TicketAnswer, any Error>]
    private(set) var count = 0

    init(_ list: [Result<TicketAnswer, any Error>]) { self.list = list }

    func next() throws -> TicketAnswer {
        count += 1
        let answer = list.count > 1 ? list.removeFirst() : list[0]
        // 每张票的 token 都不同，好查有没有重复用。
        if case .success(.ticket) = answer {
            return .ticket(VoiceTicket(url: URL(string: "ws://127.0.0.1/rtc/v1")!, token: "t\(count)"))
        }
        return try answer.get()
    }
}

@MainActor final class Rig {
    let audio = FakeAudio()
    let answers: Answers
    private(set) var links: [FakeLink] = []
    private(set) var call: VoiceCall!

    init(_ list: Result<TicketAnswer, any Error>...) {
        let answers = Answers(list)
        self.answers = answers
        call = VoiceCall(tickets: TicketSource { try await answers.next() }, audio: audio,
                         makeLink: { [unowned self] in
                             links.append(FakeLink(token: $0.token, microphone: $1))
                             return links.last
                         }, pause: { _ in try await Task.sleep(for: .milliseconds(5)) })
    }

    var link: FakeLink { links.last! }

    /// 入会并接通。
    func connect(microphone: Bool = true) async throws {
        call.join(microphone: microphone)
        try await until { !self.links.isEmpty }
        link.send.yield(.permission(true))
        link.send.yield(.connected)
        try await until { self.call.phase == .connected }
    }
}

extension Result where Success == TicketAnswer, Failure == any Error {
    static var ok: Self { .success(.ticket(VoiceTicket(url: URL(string: "ws://127.0.0.1")!, token: ""))) }
}

struct TimedOut: Error { let line: Int }

@MainActor func until(_ seconds: Double = 3, line: Int = #line, _ check: () async throws -> Bool) async throws {
    let deadline = ContinuousClock.now + .seconds(seconds)
    while try await !check() {
        guard ContinuousClock.now < deadline else { throw TimedOut(line: line) }
        try await Task.sleep(for: .milliseconds(10))
    }
}
