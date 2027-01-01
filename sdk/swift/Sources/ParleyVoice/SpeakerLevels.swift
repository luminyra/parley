/// 谁在说话。有声音立即算开始，连续安静 700 毫秒才算停，免得字句间的停顿让界面闪动。
struct SpeakerLevels {
    private var heard: [String: ContinuousClock.Instant] = [:]
    var speaking: Set<String> { Set(heard.keys) }

    /// level 是 WebRTC 统计里的 audioLevel，0 到 1。
    mutating func hear(_ sid: String, level: Double, at now: ContinuousClock.Instant) {
        if level > 0.02 { heard[sid] = now }
        else if let last = heard[sid], last.duration(to: now) >= .milliseconds(700) { heard[sid] = nil }
    }

    /// 关麦、断线或离会，不等安静的那段时间。
    mutating func silence(_ sid: String) { heard[sid] = nil }

    /// 人多时放慢，每秒最多读 40 次。
    static func interval(_ microphones: Int) -> Duration { .milliseconds(max(250, 25 * microphones)) }
}
