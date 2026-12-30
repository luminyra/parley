import ParleyVoice
import ParleyVoiceUI
import SwiftUI

/// 最小接入示例，兼作手试工具：访客粘贴邀请，或指向接入应用自己的领票接口。
@main struct DemoApp: App {
    var body: some Scene { WindowGroup { DemoForm() } }
}

private struct Meeting: Identifiable {
    let id = UUID()
    let call: VoiceCall
    let title: String
    let peer: String
    var guest: ParleyGuest?
}

private struct DemoForm: View {
    @AppStorage("base") private var base = "http://127.0.0.1:8080"
    @AppStorage("name") private var name = "访客"
    @AppStorage("endpoint") private var endpoint = ""
    // 凭证只留在内存里。
    @State private var invitation = ""
    @State private var bearer = ""
    @State private var meeting: Meeting?
    @State private var problem: String?
    @State private var busy = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("Parley 地址", text: $base)
                    TextField("你的名字", text: $name)
                    SecureField("邀请（parley_inv_…）", text: $invitation)
                    Button("用邀请加入") { redeem() }.disabled(busy || invitation.isEmpty)
                } header: { Text("访客") } footer: { Text("邀请只能用一次。离开后会归还席位。") }
                Section {
                    TextField("领票地址", text: $endpoint)
                    SecureField("你的登录凭证（可空）", text: $bearer)
                    Button("用领票地址加入") { open() }.disabled(endpoint.isEmpty)
                } header: { Text("主持人或已登录成员") } footer: {
                    Text("填接入应用自己的后端地址。应用密钥只能放在后端，不要填在这里。")
                }
                if let problem { Text(problem).foregroundStyle(.red) }
            }
            .textInputAutocapitalization(.never).autocorrectionDisabled()
            .navigationTitle("Parley 语音")
        }
        .fullScreenCover(item: $meeting) { item in
            VoiceMeetingView(call: item.call, title: item.title, peerName: item.peer) { meeting = nil }
                .onDisappear { if let guest = item.guest { Task { try? await guest.leave() } } }
        }
    }

    private func redeem() {
        guard let url = URL(string: base) else { problem = "Parley 地址不对"; return }
        busy = true
        problem = nil
        Task {
            defer { busy = false }
            do {
                let guest = try await ParleyGuest.redeem(at: url, invitation: invitation, displayName: name)
                invitation = ""
                meeting = Meeting(call: VoiceCall(tickets: guest.tickets), title: "双人语音", peer: "主持人", guest: guest)
            } catch let error as ApplicationKeyInClient { problem = error.localizedDescription
            } catch { problem = "邀请没有兑换成功，请检查地址，或重新要一份邀请" }
        }
    }

    private func open() {
        guard let url = URL(string: endpoint) else { problem = "领票地址不对"; return }
        do {
            let tickets = try TicketSource.endpoint(url, bearer: bearer.isEmpty ? nil : bearer)
            problem = nil
            meeting = Meeting(call: VoiceCall(tickets: tickets), title: "双人语音", peer: "对方")
        } catch { problem = error.localizedDescription }
    }
}
