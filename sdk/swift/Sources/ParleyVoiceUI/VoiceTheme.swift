import SwiftUI

/// 会议页的颜色。中性色和语义色已有默认值，接入方换上自己的设计令牌即可。
public struct VoiceTheme: Sendable {
    public var background, surface, text, secondaryText, danger, speaking: Color
    /// 主按钮和已打开的麦克风，以及画在它上面的字。
    public var accent, onAccent: Color

    public init(background: Color = .pair(0xFFFFFF, 0x151618), surface: Color = .pair(0xF5F6F6, 0x222629),
                text: Color = .pair(0x17181A, 0xF6F8F7), secondaryText: Color = .pair(0x6B6E73, 0xA2A6AB),
                danger: Color = .pair(0xE5484D, 0xF0595E), speaking: Color = .pair(0x1F8A5B, 0x5CCB98),
                accent: Color = .pair(0x17181A, 0xF6F8F7), onAccent: Color = .pair(0xFFFFFF, 0x17181A)) {
        self.background = background
        self.surface = surface
        self.text = text
        self.secondaryText = secondaryText
        self.danger = danger
        self.speaking = speaking
        self.accent = accent
        self.onAccent = onAccent
    }
}

public extension Color {
    /// 浅色、深色各一个 RRGGBB。
    static func pair(_ light: UInt32, _ dark: UInt32) -> Color {
        Color(uiColor: UIColor { traits in
            let hex = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: CGFloat(hex >> 16 & 0xFF) / 255, green: CGFloat(hex >> 8 & 0xFF) / 255,
                           blue: CGFloat(hex & 0xFF) / 255, alpha: 1)
        })
    }
}
