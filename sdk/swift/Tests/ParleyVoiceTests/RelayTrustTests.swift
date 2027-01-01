import Foundation
import Testing
@testable import ParleyVoice

struct RelayTrustTests {
    private actor Asked {
        var hosts: [RelayTrust.Host] = []
        func add(_ host: RelayTrust.Host) -> Int { hosts.append(host); return hosts.count }
    }

    @Test func 只问加密的中继() {
        let host = RelayTrust.Host("turns:turn.example:443?transport=tcp")
        #expect(host?.name == "turn.example" && host?.port == 443)
        #expect(RelayTrust.Host("turns:turn.example")?.port == 5349)
        #expect(RelayTrust.Host("turns:[2001:db8::1]:443")?.name == "2001:db8::1")
        for url in ["turn:turn.example:3478", "stun:turn.example", "turns:", "turns:turn.example:70000"] {
            #expect(RelayTrust.Host(url) == nil, "\(url)")
        }
    }

    @Test func 只认系统验过的证书() async {
        let asked = Asked()
        let trust = RelayTrust { host in
            let count = await asked.add(host)
            return host.name == "bad.example" ? nil : Data([UInt8(count)])
        }
        let ice = VoiceICE(servers: [.init(urls: ["turns:turn.example:443", "turn:turn.example:3478"])])
        #expect(!trust.verify(Data([1])))
        await trust.prepare(ice)
        await trust.prepare(ice)
        #expect(await asked.hosts.count == 1)
        #expect(trust.verify(Data([1])))
        // 证书换了：这次不认，下次重新验。
        #expect(!trust.verify(Data([2])))
        await trust.prepare(ice)
        #expect(trust.verify(Data([2])) && !trust.verify(Data([1])))
        await trust.prepare(VoiceICE(servers: [.init(urls: ["turns:bad.example"])]))
        #expect(!trust.verify(Data()))
    }
}
