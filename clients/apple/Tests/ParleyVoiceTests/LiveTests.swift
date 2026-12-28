import Foundation
import Testing
@testable import ParleyVoice

private let env = ProcessInfo.processInfo.environment

/// 两个真实的原生客户端经过真实的 Parley 和 parley-rtc 通话。由 Tests/live/run.sh 启动，平时跳过。
@MainActor @Suite(.enabled(if: env["PARLEY_API"] != nil), .timeLimit(.minutes(1)))
struct LiveTests {
    /// 充当接入应用的业务后端。只有它拿着应用密钥。
    struct Backend: Sendable {
        let api = URL(string: env["PARLEY_API"]!)!
        let key = env["PARLEY_APP_KEY"]!

        func post(_ path: String, _ body: [String: any Sendable] = [:]) async throws -> [String: Any] {
            let data = body.isEmpty ? nil : try JSONSerialization.data(withJSONObject: body)
            let (reply, status) = try await HTTP.post(api.appending(path: path), bearer: key, body: data)
            guard status == 200 else { throw URLError(.badServerResponse) }
            return try JSONSerialization.jsonObject(with: reply) as? [String: Any] ?? [:]
        }

        func host(_ session: String) -> TicketSource {
            TicketSource {
                let (data, status) = try await HTTP.post(api.appending(path: "\(session)/host-ticket"), bearer: key)
                return try TicketSource.decode(data, status: status)
            }
        }
    }

    /// 真的 WebRTC，只把系统声音换成合成的。
    @MainActor final class Client {
        let audio = FakeAudio()
        let call: VoiceCall
        private(set) var device: ToneDevice!
        private(set) var links: [WebRTCLink] = []

        init(_ tickets: TicketSource, tone: Double, ice: VoiceICE) {
            var made: @MainActor (VoiceTicket, Bool) -> WebRTCLink? = { _, _ in nil }
            call = VoiceCall(tickets: tickets, audio: audio, makeLink: { made($0, $1) },
                             pause: { try await Task.sleep(for: min($0, .milliseconds(500))) })
            made = { [unowned self] ticket, microphone in
                device = ToneDevice(tone: tone)
                let link = WebRTCLink(ticket: ticket, microphone: microphone, ice: ice, device: device)
                if let link { links.append(link) }
                return link
            }
        }

        func hears(_ hz: Double) async throws { try await until(10) { self.call.hearing && self.device.share(of: hz) > 0.8 } }
        func packets() async -> Int { await links.last!.inbound().packets }
    }

    @Test(arguments: ["host", "relay"])
    func 双人通话(_ path: String) async throws {
        var ice = VoiceICE()
        if path == "relay" {
            ice = VoiceICE(servers: [.init(urls: [env["PARLEY_TURN"]!], username: "probe", credential: env["PARLEY_TURN_PASSWORD"]!)],
                           relayOnly: true)
        }
        let backend = Backend()
        let made = try await backend.post("v1/backend/meetings", ["requestId": UUID().uuidString, "ownerId": "host",
                                                                 "title": "原生语音", "capacity": 2])
        let session = "v1/backend/sessions/\(made["sessionId"] as! String)"
        let invited = try await backend.post("\(session)/invitations")
        let seat = "\(session)/guests/\(invited["guestId"] as! String)"
        let person = try await ParleyGuest.redeem(at: backend.api, invitation: invited["invitation"] as! String, displayName: "访客")

        let host = Client(backend.host(session), tone: 440, ice: ice)
        let guest = Client(person.tickets, tone: 880, ice: ice)
        defer { host.call.leave(); guest.call.leave() }

        // 等候 → 放行；进去后麦克风是关的，要本人打开。
        guest.call.join()
        try await until { guest.call.phase == .waiting }
        #expect(guest.links.isEmpty && !guest.audio.active)
        host.call.join()
        try await until(10) { host.call.phase == .connected }
        #expect(!host.call.hearing)
        _ = try await backend.post("\(seat)/admit")
        try await until(10) { guest.call.phase == .connected }
        #expect(!guest.call.microphoneOn)

        // 双向：各自解码出对方的频率。
        try await guest.hears(440)
        #expect(host.device.share(of: 880) < 0.1)
        #expect(guest.call.setMicrophone(true))
        try await host.hears(880)
        for client in [host, guest] {
            let audio = await client.links.last!.inbound()
            #expect(audio.codec == "audio/opus" && audio.path == path && audio.packets > 0)
        }

        // 禁麦：即使客户端硬开采集，节点也不转发。
        func silent() async throws {
            guest.links.last!.setMicrophone(true)
            try await Task.sleep(for: .milliseconds(300))
            let before = await host.packets()
            try await Task.sleep(for: .milliseconds(700))
            #expect(await host.packets() == before)
        }
        _ = try await backend.post("\(seat)/mute")
        try await until(8) { !guest.call.microphoneAllowed }
        #expect(!guest.call.microphoneOn && !guest.call.setMicrophone(true))
        try await silent()

        // 断信令：换新票重连，禁麦仍有效，主持人不受影响。
        guest.links.last!.cutSignal()
        try await until(12) { guest.links.count == 2 && guest.call.phase == .connected }
        #expect(!guest.call.microphoneAllowed && host.links.count == 1)
        try await silent()
        try await guest.hears(440)

        // 全场禁麦盖过个人解禁；都解除后仍要本人开麦。
        guest.links.last!.setMicrophone(false)
        _ = try await backend.post("\(session)/microphone-policy", ["muted": true])
        _ = try await backend.post("\(seat)/unmute")
        try await Task.sleep(for: .seconds(2))
        #expect(!guest.call.microphoneAllowed)
        _ = try await backend.post("\(session)/microphone-policy", ["muted": false])
        try await until(8) { guest.call.microphoneAllowed }
        #expect(!guest.call.microphoneOn)
        #expect(guest.call.setMicrophone(true))
        try await host.hears(880)

        // 同一身份在另一台设备入会，这一台退出且不抢回来。
        let second = Client(person.tickets, tone: 880, ice: ice)
        defer { second.call.leave() }
        second.call.join()
        try await until(10) { second.call.phase == .connected }
        try await until { guest.call.phase == .ended(.replaced) }
        try await until { !guest.device.running }
        #expect(guest.links.count == 2 && !guest.audio.active)

        // 移出、结束都是终态。
        _ = try await backend.post("\(seat)/remove")
        try await until(8) { second.call.phase == .ended(.removed) }
        second.call.join()
        try await until { second.call.phase == .ended(.removed) }
        #expect(second.links.count == 1)
        _ = try await backend.post("\(session)/end")
        try await until(8) { host.call.phase == .ended(.ended) }
        #expect(host.links.count == 1 && !host.audio.active)
        try await until { !host.device.running }
    }
}
