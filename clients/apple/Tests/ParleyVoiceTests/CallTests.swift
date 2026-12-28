import Foundation
import Network
import Synchronization
import Testing
@testable import ParleyVoice

/// 会议状态的规则。用假的连接，不联网、不碰声音。
@MainActor struct CallTests {
    @Test func 信令通了但媒体没通不算接通() async throws {
        let rig = Rig(.ok)
        rig.call.join()
        try await until { !rig.links.isEmpty }
        rig.link.send.yield(.permission(true))
        try await Task.sleep(for: .milliseconds(50))
        #expect(rig.call.phase == .connecting)
        #expect(rig.call.connectedAt == nil)
    }

    @Test func 没收到对方的包就不说在听() async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        try await Task.sleep(for: .milliseconds(1200))
        #expect(!rig.call.hearing)
        rig.link.audio = Inbound(packets: 50, level: 0.3)
        try await until { rig.call.hearing && rig.call.remoteSpeaking }
        try await until { !rig.call.hearing } // 包数不再增长
    }

    @Test func 解禁后要本人重新开麦() async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        #expect(rig.link.microphone)
        rig.link.send.yield(.permission(false))
        try await until { !rig.call.microphoneAllowed }
        #expect(!rig.call.microphoneOn && !rig.link.microphone)
        #expect(!rig.call.setMicrophone(true))
        rig.link.send.yield(.permission(true))
        try await until { rig.call.microphoneAllowed }
        #expect(!rig.call.microphoneOn && !rig.link.microphone)
        #expect(rig.call.setMicrophone(true))
        #expect(rig.link.microphone)
    }

    @Test func 断线换新票并保留关麦() async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        rig.call.setMicrophone(false)
        rig.link.send.yield(.finished(nil))
        try await until { rig.links.count == 2 }
        #expect(rig.call.phase == .reconnecting)
        #expect(rig.links.map(\.token) == ["t1", "t2"])
        #expect(!rig.link.microphone)
        rig.link.send.yield(.connected)
        try await until { rig.call.phase == .connected }
        #expect(rig.audio.activations == 1)
    }

    @Test(arguments: [VoiceEnd.removed, .ended, .replaced, .closed])
    func 终态不重连并释放(_ reason: VoiceEnd) async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        rig.link.send.yield(.finished(reason))
        try await until { rig.call.phase == .ended(reason) }
        try await Task.sleep(for: .milliseconds(50))
        #expect(await rig.answers.count == 1)
        #expect(!rig.audio.active && !rig.call.microphoneOn)
    }

    @Test(arguments: [(TicketRefusal.unauthorized, VoiceEnd.unauthorized), (.removed, .removed), (.ended, .ended)])
    func 重连时被拒绝就停(_ refusal: TicketRefusal, _ reason: VoiceEnd) async throws {
        let rig = Rig(.ok, .failure(refusal))
        try await rig.connect()
        rig.link.send.yield(.finished(nil))
        try await until { rig.call.phase == .ended(reason) }
        #expect(rig.links.count == 1 && !rig.audio.active)
    }

    @Test func 重试有上限() async throws {
        let rig = Rig(.failure(URLError(.notConnectedToInternet)))
        rig.call.join()
        try await until { rig.call.phase == .ended(.disconnected) }
        #expect(await rig.answers.count == 7) // 第一次加 6 次重试
        #expect(!rig.audio.active)
    }

    @Test func 刚连上就断不会重置次数() async throws {
        let rig = Rig(.ok)
        rig.call.join()
        for n in 1...7 {
            try await until { rig.links.count == n }
            rig.link.send.yield(.connected)
            rig.link.send.yield(.finished(nil))
        }
        try await until { rig.call.phase == .ended(.disconnected) }
    }

    @Test func 等候时不占用麦克风_进去后是关的() async throws {
        let rig = Rig(.success(.waiting), .success(.waiting), .success(.syncing), .ok)
        rig.call.join(microphone: true)
        try await until { rig.call.phase == .waiting }
        #expect(!rig.audio.active)
        try await until { !rig.links.isEmpty }
        #expect(!rig.link.microphone)
        rig.link.send.yield(.permission(true))
        rig.link.send.yield(.connected)
        try await until { rig.call.phase == .connected }
        #expect(!rig.call.microphoneOn)
    }

    @Test func 没有权限就不领票() async throws {
        let rig = Rig(.ok)
        rig.audio.granted = false
        rig.call.join()
        try await until { rig.call.phase == .ended(.microphoneDenied) }
        #expect(await rig.answers.count == 0)
    }

    @Test func 音频会话失败就不连() async throws {
        let rig = Rig(.ok)
        rig.audio.failure = URLError(.unknown)
        rig.call.join()
        try await until { rig.call.phase == .ended(.audioUnavailable) }
        #expect(rig.links.isEmpty)
    }

    @Test func 离开立即释放_还能再进() async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        rig.call.leave()
        #expect(rig.call.phase == .ended(.left))
        #expect(rig.link.closed && !rig.audio.active && !rig.call.microphoneOn && !rig.call.setMicrophone(true))
        rig.call.leave()
        rig.call.join()
        try await until { rig.links.count == 2 }
        rig.link.send.yield(.connected)
        try await until { rig.call.phase == .connected }
        #expect(rig.audio.active)
    }

    @Test func 领票途中离开就不再连() async throws {
        let gate = AsyncStream<Void>.makeStream()
        let audio = FakeAudio()
        var made = 0
        let call = VoiceCall(tickets: TicketSource {
            for await _ in gate.stream { break }
            return .ticket(VoiceTicket(url: URL(string: "ws://127.0.0.1")!, token: "t"))
        }, audio: audio, makeLink: { _, _ in made += 1; return nil }, pause: { _ in })
        call.join()
        try await Task.sleep(for: .milliseconds(30))
        call.leave()
        gate.continuation.yield()
        try await Task.sleep(for: .milliseconds(50))
        #expect(made == 0 && !audio.active && call.phase == .ended(.left))
    }

    @Test func 音频服务重启会换一条连接() async throws {
        let rig = Rig(.ok)
        try await rig.connect()
        rig.audio.onEvent(.interrupted(true))
        #expect(rig.call.interrupted)
        rig.audio.onEvent(.interrupted(false))
        rig.audio.onEvent(.reset)
        try await until { rig.links.count == 2 }
        #expect(rig.call.phase == .reconnecting && rig.links[0].closed)
    }
}

struct WireTests {
    @Test func 旧发布与未知视频层不影响成员快照() throws {
        let json = #"[{"id":"single","source":"camera"},{"id":"layered","source":"screen","layers":["low","unknown","high"]}]"#
        let tracks = try JSONDecoder().decode([MeetingParticipant.Track].self, from: Data(json.utf8))
        #expect(tracks.map(\.layers) == [[], [.low, .high]])
    }

    private func decode(_ json: String, _ status: Int = 200) throws -> TicketAnswer {
        try TicketSource.decode(Data(json.utf8), status: status)
    }

    @Test func 票() throws {
        let good = #"{"url":"wss://rtc.example/rtc/v1","token":"abc","role":"guest","protocol":"parley-rtc.v1"}"#
        #expect(try decode(good) == .ticket(VoiceTicket(url: URL(string: "wss://rtc.example/rtc/v1")!, token: "abc")))
        #expect(try decode(#"{"state":"waiting"}"#) == .waiting)
        #expect(try decode(#"{"state":"syncing"}"#) == .syncing)
        // 缺失协议版本时拒绝连接。
        #expect(throws: URLError.self) { try decode(#"{"url":"wss://x/rtc","token":"abc","role":"guest"}"#) }
        #expect(throws: URLError.self) { try decode(good.replacingOccurrences(of: "wss:", with: "https:")) }
    }

    @Test(arguments: [(401, TicketRefusal.unauthorized), (403, .removed), (404, .ended), (410, .ended)])
    func 拒绝(_ status: Int, _ refusal: TicketRefusal) {
        #expect(throws: refusal) { try decode("{}", status) }
    }

    @Test func 服务故障可以重试() {
        #expect(throws: URLError.self) { try decode("{}", 503) }
    }

    @Test func 票不会被打印出来() {
        let ticket = VoiceTicket(url: URL(string: "wss://rtc.example/rtc/v1")!, token: "SECRET")
        #expect(!"\(ticket) \(String(reflecting: ticket))".contains("SECRET"))
    }

    /// 接一个真的本机端口数连接，确认密钥没有发出去。
    @Test func 应用密钥抛错且不发请求() async throws {
        let listener = try NWListener(using: .tcp, on: .any)
        let (connections, seen) = AsyncStream<Void>.makeStream()
        let count = Mutex(0)
        listener.newConnectionHandler = { connection in
            count.withLock { $0 += 1 }
            connection.cancel()
            seen.yield()
        }
        let (ready, started) = AsyncStream<Void>.makeStream()
        listener.stateUpdateHandler = { if $0 == .ready { started.yield() } }
        listener.start(queue: .global())
        defer { listener.cancel() }
        for await _ in ready { break }
        let url = URL(string: "http://127.0.0.1:\(listener.port!.rawValue)")!

        for key in ["parley_sk_SECRET", " Bearer parley_sk_SECRET"] {
            #expect(throws: ApplicationKeyInClient()) { try TicketSource.endpoint(url, bearer: key) }
            #expect(throws: ApplicationKeyInClient()) { try ParleyGuest(base: url, credential: key) }
            await #expect(throws: ApplicationKeyInClient()) {
                try await ParleyGuest.redeem(at: url, invitation: key, displayName: "访客")
            }
        }
        #expect(count.withLock { $0 } == 0)
        let error = ApplicationKeyInClient()
        #expect(!"\(error) \(String(reflecting: error)) \(error.localizedDescription)".contains("SECRET"))

        // 对照：正常凭证确实会连到这个端口。
        await #expect(throws: URLError.self) {
            _ = try await TicketSource.endpoint(url, bearer: "user-token").fetch()
        }
        for await _ in connections { break }
        #expect(count.withLock { $0 } > 0)
    }

    @Test func 信令() throws {
        func message(_ json: String) throws -> SignalMessage { try SignalMessage(Data(json.utf8)) }
        #expect(try message(#"{"type":"answer","sdp":"v=0","microphone":false}"#) == .answer(sdp: "v=0", microphone: false))
        #expect(try message(#"{"type":"permissions","microphone":true}"#) == .permissions(microphone: true))
        #expect(try message(#"{"type":"leave","reason":"replaced"}"#) == .leave(.replaced))
        #expect(try message(#"{"type":"leave","reason":"新原因"}"#) == .leave(.closed))
        #expect(throws: (any Error).self) { try message(#"{"type":"answer","sdp":"v=0"}"#) }
        #expect(throws: (any Error).self) { try message(#"{"type":"offer"}"#) }
    }
}
