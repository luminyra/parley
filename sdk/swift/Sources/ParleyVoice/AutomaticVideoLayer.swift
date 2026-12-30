import Foundation

struct VideoReception {
    let packets, lost, frames, freezes: Int64
    let ssrc: String
    var freezeDuration: Double = 0
}

/// 每条自动订阅单独计算窗口；新 PeerConnection 的累计计数从头开始。
struct AutomaticVideoLayer {
    var target = MeetingVideoLayer.high
    private var healthy = 0, bad = 0, required = 8
    private var probing = false

    mutating func resetWindows() { healthy = 0; bad = 0 }

    mutating func failedProbe() -> Bool {
        guard probing, target == .high else { return false }
        required = min(32, required * 2)
        lower()
        return true
    }

    private mutating func lower() {
        target = .low
        probing = false
        resetWindows()
    }

    mutating func observe(previous: VideoReception?, current: VideoReception?, screen: Bool) -> Bool {
        guard let a = previous, let b = current, a.ssrc == b.ssrc, b.packets >= a.packets, b.frames >= a.frames else { resetWindows(); return false }
        let received = b.packets - a.packets, lost = max(0, b.lost - a.lost)
        let stalled = b.frames == a.frames && (b.freezes > a.freezes || b.freezeDuration > a.freezeDuration || (!screen && (a.frames > 0 || received == 0)))
        if stalled || (lost > 0 && Double(lost) / Double(lost + received) >= 0.08) {
            healthy = 0; bad += 1
            if target == .high && bad >= 2 {
                if !failedProbe() { lower() }
                return true
            }
        } else if b.frames > a.frames {
            bad = 0; healthy += 1
            if target == .low && healthy >= required { target = .high; probing = true; resetWindows(); return true }
            if target == .high && healthy >= 8 { required = 8; probing = false }
        } else { resetWindows() }
        return false
    }
}
