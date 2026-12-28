import ParleyVoice
import SwiftUI

/// 双人语音会议页：入会前、等候、通话、结束都在这一页。
///
/// 离开这一页就离开会议。要做「最小化后继续通话」，请自己持有 ``VoiceCall`` 并另写界面。
public struct VoiceMeetingView: View {
    private let call: VoiceCall
    private let title: String
    private let peerName: String
    private let theme: VoiceTheme
    private let onClose: @MainActor () -> Void
    @State private var microphone = true
    @State private var lifted = false
    @Environment(\.verticalSizeClass) private var height
    @Environment(\.accessibilityReduceMotion) private var still
    @Environment(\.openURL) private var openURL

    /// `onClose` 收起页面。媒体在它之前已经断开。
    public init(call: VoiceCall, title: String, peerName: String, theme: VoiceTheme = VoiceTheme(),
                onClose: @escaping @MainActor () -> Void) {
        self.call = call
        self.title = title
        self.peerName = peerName
        self.theme = theme
        self.onClose = onClose
    }

    public var body: some View {
        // 横着的 iPhone 放不下上下排，改成左右排。
        let layout = height == .compact ? AnyLayout(HStackLayout(spacing: 32)) : AnyLayout(VStackLayout(spacing: 32))
        layout {
            // 字号调得很大时放不下，改成能滚动，按钮始终露在外面。
            ViewThatFits(in: .vertical) {
                person
                ScrollView { person.padding(.vertical, 8) }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            VStack(spacing: 16) {
                if let notice { NoticeRow(text: notice, theme: theme) }
                actions
            }
            .frame(maxWidth: 420)
        }
        .padding(24)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .foregroundStyle(theme.text)
        .background(theme.background.ignoresSafeArea())
        .animation(still ? nil : .easeOut(duration: 0.24), value: call.phase)
        .onChange(of: call.microphoneAllowed) { _, allowed in lifted = allowed }
        .onChange(of: call.microphoneOn) { _, on in if on { lifted = false } }
        .onChange(of: earpiece, initial: true) { _, on in UIDevice.current.isProximityMonitoringEnabled = on }
        .onDisappear {
            call.leave()
            UIDevice.current.isProximityMonitoringEnabled = false
        }
    }

    /// 贴着耳朵听时熄屏，免得脸碰到按钮。
    private var earpiece: Bool { call.phase == .connected && !call.speakerOn }

    private var person: some View {
        VStack(spacing: 14) {
            Text(peerName.prefix(1))
                .font(.system(size: 44, weight: .semibold))
                .frame(width: 112, height: 112)
                .background(theme.surface, in: Circle())
                .overlay {
                    Circle().stroke(theme.speaking, lineWidth: 4).padding(-6).opacity(call.remoteSpeaking ? 1 : 0)
                        .animation(still ? nil : .easeOut(duration: 0.24), value: call.remoteSpeaking)
                }
                .accessibilityHidden(true)
            Text(title).font(.title2.weight(.semibold)).multilineTextAlignment(.center).lineLimit(2)
            Text(peerName).font(.body).lineLimit(1)
            HStack(spacing: 8) {
                if busy { ProgressView().controlSize(.small) }
                Text(status)
                if call.phase == .connected, let since = call.connectedAt {
                    Text(since, style: .timer).monospacedDigit()
                }
            }
            .font(.subheadline).foregroundStyle(theme.secondaryText).multilineTextAlignment(.center)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("parley-status")
        }
    }

    private var busy: Bool { [.waiting, .connecting, .reconnecting].contains(call.phase) }

    /// 只说确实发生了的事：连上了但没有对方的音频包，就不说「通话中」。
    private var status: String {
        switch call.phase {
        case .idle: text("status.idle")
        case .waiting: text("status.waiting")
        case .connecting: text("status.connecting")
        case .connected: call.hearing ? text("status.talking") : text("status.silent")
        case .reconnecting: text("status.reconnecting")
        case let .ended(reason): reason.words
        }
    }

    private var notice: String? {
        switch call.phase {
        case .waiting: text("notice.waiting")
        case .connected, .reconnecting:
            if call.interrupted { text("notice.interrupted") }
            else if !call.microphoneAllowed { text("notice.muted") }
            else if lifted && !call.microphoneOn { text("notice.lifted") }
            else { nil }
        default: nil
        }
    }

    @ViewBuilder private var actions: some View {
        switch call.phase {
        case .idle:
            Toggle(text("join.microphone"), isOn: $microphone).tint(theme.speaking)
            wide(text("join"), id: "join") { call.join(microphone: microphone) }
            plain(text("close"), id: "close") { onClose() }
        case .waiting:
            plain(text("leave"), id: "leave") { call.leave() }
        case .connecting, .connected, .reconnecting:
            HStack(alignment: .top, spacing: 28) {
                RoundButton(label: call.microphoneOn ? text("microphone.on") : text("microphone.off"),
                            icon: call.microphoneOn ? "mic.fill" : "mic.slash.fill", id: "microphone",
                            fill: call.microphoneOn ? theme.accent : theme.surface,
                            ink: call.microphoneOn ? theme.onAccent : theme.text) {
                    call.setMicrophone(!call.microphoneOn)
                }
                .disabled(!call.microphoneAllowed)
                .accessibilityHint(call.microphoneAllowed ? "" : text("notice.muted"))
                // iPad 没有听筒，切不了。
                if UIDevice.current.userInterfaceIdiom == .phone {
                    RoundButton(label: text("speaker"), icon: call.speakerOn ? "speaker.wave.3.fill" : "speaker.fill",
                                id: "speaker", fill: call.speakerOn ? theme.accent : theme.surface,
                                ink: call.speakerOn ? theme.onAccent : theme.text) {
                        call.setSpeaker(!call.speakerOn)
                    }
                    .disabled(call.phase != .connected)
                    .accessibilityAddTraits(call.speakerOn ? .isSelected : [])
                }
                RoundButton(label: text("leave"), icon: "phone.down.fill", id: "leave",
                            fill: theme.danger, ink: .white) { call.leave() }
            }
        case let .ended(reason):
            if reason == .microphoneDenied {
                wide(text("settings"), id: "settings") {
                    if let url = URL(string: UIApplication.openSettingsURLString) { openURL(url) }
                }
            }
            if reason == .microphoneDenied {
                plain(text("rejoin"), id: "rejoin") { call.join(microphone: microphone) }
            } else if reason.canRejoin {
                wide(text("rejoin"), id: "rejoin") { call.join(microphone: microphone) }
            }
            plain(text("close"), id: "close") { onClose() }
        }
    }

    private func wide(_ label: String, id: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(label).font(.body.weight(.semibold)).frame(maxWidth: .infinity, minHeight: 46)
                .foregroundStyle(theme.onAccent)
                .background(theme.accent, in: RoundedRectangle(cornerRadius: 14))
        }
        .buttonStyle(.plain).accessibilityIdentifier("parley-\(id)")
    }

    private func plain(_ label: String, id: String, action: @escaping () -> Void) -> some View {
        Button(action: action) { Text(label).frame(maxWidth: .infinity, minHeight: 44).contentShape(Rectangle()) }
            .buttonStyle(.plain).accessibilityIdentifier("parley-\(id)")
    }
}

private struct NoticeRow: View {
    let text: String
    let theme: VoiceTheme

    var body: some View {
        Text(text).font(.subheadline).multilineTextAlignment(.center)
            .padding(.horizontal, 16).padding(.vertical, 12).frame(maxWidth: .infinity)
            .background(theme.surface, in: RoundedRectangle(cornerRadius: 12))
            .accessibilityIdentifier("parley-notice")
    }
}

private struct RoundButton: View {
    let label, icon, id: String
    let fill, ink: Color
    let action: () -> Void
    @Environment(\.isEnabled) private var enabled

    var body: some View {
        Button(action: action) {
            VStack(spacing: 8) {
                Image(systemName: icon).font(.title2).frame(width: 64, height: 64)
                    .foregroundStyle(ink).opacity(enabled ? 1 : 0.5).background(fill, in: Circle())
                Text(label).font(.caption).multilineTextAlignment(.center).opacity(enabled ? 1 : 0.6)
            }
            .frame(minWidth: 72).contentShape(Rectangle())
        }
        .buttonStyle(.plain).accessibilityLabel(label).accessibilityIdentifier("parley-\(id)")
    }
}

func text(_ key: String) -> String { Bundle.module.localizedString(forKey: key, value: nil, table: nil) }

private extension VoiceEnd {
    var words: String {
        switch self {
        case .left: text("end.left")
        case .removed: text("end.removed")
        case .ended: text("end.ended")
        case .replaced: text("end.replaced")
        case .unauthorized: text("end.unauthorized")
        case .disconnected: text("end.disconnected")
        case .microphoneDenied: text("end.microphone")
        case .audioUnavailable: text("end.audio")
        case .closed: text("end.closed")
        }
    }
}
