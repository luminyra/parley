import Foundation
import Testing
@preconcurrency import WebRTC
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

/// 由 Go 互通测试启动。两端都完成鉴频后才离会。
@MainActor @Suite(.enabled(if: env["PARLEY_WEB_TICKET"] != nil))
struct BrowserInteropTests {
    @Test func 浏览器双向语音() async throws {
        let url = try #require(env["PARLEY_WEB_TICKET"].flatMap(URL.init(string:)))
        let client = LiveTests.Client(try TicketSource.endpoint(url), tone: 440, ice: VoiceICE())
        defer { client.call.leave() }
        client.call.join()
        try await until(10) { client.call.phase == .connected }
        try await client.hears(880)
        let stats = await client.links.last!.inbound()
        #expect(stats.codec == "audio/opus" && stats.path == "host" && stats.packets > 0)
        let (_, status) = try await HTTP.post(url.deletingLastPathComponent().appending(path: "heard"), bearer: nil)
        #expect(status == 204)
    }
}

private final class FrameProbe: NSObject, RTCVideoRenderer, @unchecked Sendable {
    private let lock = NSLock()
    private var dimensions: CGSize = .zero
    var size: CGSize { lock.withLock { dimensions } }
    var hasFrame: Bool { size != .zero }
    func setSize(_ size: CGSize) {}
    func renderFrame(_ frame: RTCVideoFrame?) {
        guard let frame, frame.width > 0, frame.height > 0 else { return }
        lock.withLock { dimensions = CGSize(width: Int(frame.width), height: Int(frame.height)) }
    }
}

/// 只接收浏览器的合成视频，无需使用本机摄像头或音频设备。
@MainActor @Suite(.enabled(if: env["PARLEY_VIDEO_TICKET"] != nil))
struct ManagedVideoTests {
    @Test func 受管会议收到浏览器画面() async throws {
        let url = try #require(env["PARLEY_VIDEO_TICKET"].flatMap(URL.init(string:)))
        let audio = FakeAudio()
        weak var peer: MeetingPipe?
        var withoutRoute = false
        var attempts = 0
        let call = MeetingCall(tickets: try .endpoint(url), ice: .init(), audio: audio) { source, id, factory, ice in
            attempts += 1
            let pipe = try MeetingPipe(source: source, remoteID: id, factory: factory, ice: withoutRoute ? .init(relayOnly: true) : ice)
            withoutRoute = false
            peer = pipe
            return pipe
        }
        var selected: String?
        var renderers: [FrameProbe] = []
        call.onRemoteTrack = { _, track in
            guard let video = track as? RTCVideoTrack else { return }
            let renderer = FrameProbe()
            renderers.append(renderer)
            video.add(renderer)
        }
        call.onParticipants = { [weak call] members in
            guard selected == nil, let camera = members.first(where: { $0.identity == "host" })?.tracks.first(where: { $0.source == .camera }) else { return }
            selected = camera.id
            call?.subscribe(camera.id)
        }
        defer { call.leave() }
        try await call.connect()
        try await until(30) { renderers.first?.hasFrame == true }
        let id = try #require(selected)
        let firstConnection = try #require(call.connectionID)
        if env["PARLEY_TEST_VIDEO_LAYERS"] == "1" {
            try await until(10) { call.participants.flatMap(\.tracks).contains { $0.id == id && $0.layers == [.low, .high] } }
            let high = CGSize(width: 640, height: 360), low = CGSize(width: 320, height: 180)
            try await until(15) { renderers.last?.size == high }
            func expectLayer(_ layer: MeetingVideoLayer, _ size: CGSize) async throws {
                let count = renderers.count
                call.subscribe(id, layer: layer)
                try await until(15) { renderers.count == count + 1 && renderers.last?.size == size }
            }
            try await expectLayer(.low, low)
            call.subscribe(id, layer: .low)
            call.subscribe(id)
            let count = renderers.count
            audio.onEvent(.interrupted(true))
            try await call.connect()
            try await until(15) { renderers.count == count + 1 && renderers.last?.size == low }
            try await expectLayer(.high, high)
            try await expectLayer(.low, low)
            call.unsubscribe(id)
            call.subscribe(id)
            try await until(15) { renderers.last?.size == high }
            let beforeCancel = attempts
            let onRemoteTrack = call.onRemoteTrack
            call.onRemoteTrack = { [weak call] trackID, track in
                onRemoteTrack(trackID, track)
                if trackID == id && track == nil { call?.unsubscribe(id) }
            }
            call.subscribe(id, layer: .low)
            #expect(attempts == beforeCancel && call.remoteTracks[id] == nil && call.preferredVideoLayer(id) == nil)
            call.onRemoteTrack = onRemoteTrack
            call.subscribe(id)
            try await until(15) { attempts == beforeCancel + 1 && call.remoteTracks[id] != nil && renderers.last?.size == high }
            let (_, status) = try await HTTP.post(url.deletingLastPathComponent().appending(path: "observed"), bearer: nil)
            #expect(status == 204)
            return
        }
        audio.onEvent(.interrupted(true))
        #expect(call.connectionID == nil && call.remoteTracks.isEmpty && !audio.active)
        try await call.connect()
        #expect(call.connectionID != firstConnection)
        try await until(10) { renderers.count == 2 && renderers[1].hasFrame }
        let (_, status) = try await HTTP.post(url.deletingLastPathComponent().appending(path: "observed"), bearer: nil)
        #expect(status == 204)

        // 断线窗口仍可撤销选择。再次入会后等待成员快照，显式订阅才会生成第三条可解码轨。
        audio.onEvent(.interrupted(true))
        call.unsubscribe(id)
        try await call.connect()
        try await until { call.participants.contains { $0.tracks.contains { $0.id == id } } }
        try await Task.sleep(for: .seconds(1))
        #expect(renderers.count == 2 && call.remoteTracks.isEmpty)
        call.subscribe(id)
        try await until(10) { renderers.count == 3 && renderers[2].hasFrame }

        // 用户可以在信令已断开时决定退出；后续主动入会不延续原来的选择。
        audio.onEvent(.interrupted(true))
        call.leave()
        try await call.connect()
        try await until { call.participants.contains { $0.tracks.contains { $0.id == id } } }
        try await Task.sleep(for: .seconds(1))
        #expect(renderers.count == 3 && call.remoteTracks.isEmpty)

        // 在同一条真实信令上单独注入底层连接失败，每次重建都须再次解码画面。
        let sid = call.connectionID
        var errors: [String] = []
        call.onTrackError = { _, reason in errors.append(reason) }
        call.subscribe(id)
        try await until(15) { renderers.count == 4 && renderers.last?.hasFrame == true }
        func loseTrack() throws {
            let old = try #require(peer)
            old.observer.peerConnection(old.pc, didChange: RTCPeerConnectionState.failed)
        }
        for expected in 5...7 {
            try loseTrack()
            try await until(15) { renderers.count == expected && renderers.last?.hasFrame == true }
        }
        try loseTrack()
        try await until { errors == ["transport_failed"] }
        call.subscribe(id)
        try await Task.sleep(for: .milliseconds(700))
        #expect(renderers.count == 7 && call.remoteTracks.isEmpty && call.connectionID == sid)

        // 显式重选开新预算；退避期间取消则不会再次订阅。
        call.unsubscribe(id)
        call.subscribe(id)
        try await until(15) { renderers.count == 8 && renderers.last?.hasFrame == true }
        try loseTrack()
        try await until { call.remoteTracks.isEmpty }
        call.unsubscribe(id)
        try await Task.sleep(for: .seconds(1))
        #expect(renderers.count == 8 && call.connectionID == sid && errors.count == 1)

        // 新订阅强制只走中继且不给 TURN 地址，首个 PeerConnection 无可用 ICE 路径。
        let before = attempts
        withoutRoute = true
        call.subscribe(id)
        try await until(40) { attempts == before + 2 && call.remoteTracks[id] != nil && renderers.last?.hasFrame == true }
        #expect(call.connectionID == sid && errors.count == 1)
    }
}

/// 只替换采集设备。发送器、VP8 编码、双层协商和浏览器解码均走真实路径。
@MainActor @Suite(.enabled(if: env["PARLEY_PUBLISH_TICKET"] != nil))
struct ManagedPublishTests {
    @Test func 浏览器收到原生双层视频() async throws {
        let url = try #require(env["PARLEY_PUBLISH_TICKET"].flatMap(URL.init(string:)))
        var frames: Task<Void, Never>?
        var peer: MeetingPipe?
        let call = MeetingCall(tickets: try .endpoint(url), ice: .init(), audio: FakeAudio()) { source, id, factory, ice in
            let pipe = try MeetingPipe(source: source, remoteID: id, factory: factory, ice: ice)
            peer = pipe
            let video = factory.videoSource(forScreenCast: source == .screen)
            let capturer = RTCVideoCapturer(delegate: video)
            pipe.local = factory.videoTrack(with: video, trackId: pipe.id)
            frames = Task { @MainActor in
                var shade: UInt8 = 0
                while !Task.isCancelled {
                    autoreleasepool {
                        var pixel: CVPixelBuffer?
                        guard CVPixelBufferCreate(nil, 640, 360, kCVPixelFormatType_32BGRA, nil, &pixel) == kCVReturnSuccess, let pixel else { return }
                        CVPixelBufferLockBaseAddress(pixel, [])
                        memset(CVPixelBufferGetBaseAddress(pixel), Int32(shade), CVPixelBufferGetBytesPerRow(pixel) * 360)
                        CVPixelBufferUnlockBaseAddress(pixel, [])
                        let frame = RTCVideoFrame(buffer: RTCCVPixelBuffer(pixelBuffer: pixel), rotation: ._0,
                                                  timeStampNs: Int64(DispatchTime.now().uptimeNanoseconds))
                        video.capturer(capturer, didCapture: frame)
                    }
                    shade &+= 7
                    try? await Task.sleep(for: .milliseconds(50))
                }
            }
            return pipe
        }
        defer { frames?.cancel(); call.leave() }
        var errors: [String] = []
        call.onTrackError = { _, reason in errors.append(reason) }
        try await call.connect()
        for source in [MeetingSource.camera, .screen] {
            try call.publish(source)
            try await until(15) { !errors.isEmpty || call.localTracks[source] != nil }
            try #require(errors.isEmpty, "发布失败 \(errors)")
            var request = URLRequest(url: url.deletingLastPathComponent().appending(path: "await/\(source.rawValue)"), timeoutInterval: 35)
            request.httpMethod = "POST"
            let (_, response) = try await URLSession.shared.data(for: request)
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            if status != 204, let peer {
                let report = await peer.pc.statistics()
                let keys = ["rid", "framesEncoded", "bytesSent", "frameWidth", "frameHeight", "state", "dtlsState", "mimeType", "frames", "width", "height"]
                for row in report.statistics.values where ["outbound-rtp", "media-source", "transport", "codec"].contains(row.type) { print("publisher", row.type, row.values.filter { keys.contains($0.key) }) }
            }
            try #require(status == 204, "浏览器未收到 \(source) 的两种尺寸，状态 \(status)")
            call.unpublish(source)
            frames?.cancel()
        }
    }
}

/// TURN 上行限速期间，各阶段都检查节点返回的层和当前渲染器的真实帧。
@MainActor @Suite(.enabled(if: env["PARLEY_ADAPTIVE_TICKET"] != nil))
struct ManagedAdaptiveTests {
    @Test func 原生自动选择视频层() async throws {
        let url = try #require(env["PARLEY_ADAPTIVE_TICKET"].flatMap(URL.init(string:)))
        let call = MeetingCall(tickets: try .endpoint(url), ice: .init(), audio: FakeAudio())
        var camera: String?, renderer: FrameProbe?
        call.onParticipants = { [weak call] members in
            for track in members.first(where: { $0.identity == "host" })?.tracks ?? [] {
                if track.source == .camera { camera = track.id }
                call?.subscribe(track.id)
            }
        }
        call.onRemoteTrack = { _, track in
            guard let video = track as? RTCVideoTrack else { return }
            let probe = FrameProbe(); renderer = probe; video.add(probe)
        }
        defer { call.leave() }
        try await call.connect()
        let sid = call.connectionID
        func post(_ path: String) async throws {
            let (_, status) = try await HTTP.post(url.deletingLastPathComponent().appending(path: path), bearer: nil)
            try #require(status == (path == "restore" ? 200 : 204))
        }
        func decoded(_ layer: MeetingVideoLayer) async throws {
            let size = layer == .low ? CGSize(width: 320, height: 180) : CGSize(width: 640, height: 360)
            try await until(40) { camera.flatMap { call.receivingLayers[$0] } == layer && renderer?.size == size }
            try await post("decoded/\(layer.rawValue)")
        }
        try await decoded(.high)
        let id = try #require(camera)
        let locked = try #require(call.remoteTracks[id])
        call.subscribe(id, layer: .high)
        try await post("impair")
        for _ in 0..<5 {
            try await Task.sleep(for: .seconds(1))
            try #require(call.preferredVideoLayer(id) == .high && call.receivingLayers[id] == .high && call.remoteTracks[id] === locked)
        }
        call.subscribe(id, layer: nil)
        #expect(call.preferredVideoLayer(id) == nil)
        try await decoded(.low)
        try await post("restore")
        try await decoded(.high)
        #expect(call.connectionID == sid)
    }
}
