import Testing
@testable import ParleyVoice

struct SpeakerLevelsTests {
    private let start = ContinuousClock.now

    @Test func 有声音立即算说话且短停顿不算说完() {
        var levels = SpeakerLevels()
        levels.hear("a", level: 0.02, at: start)
        #expect(levels.speaking.isEmpty)
        levels.hear("a", level: 0.3, at: start)
        levels.hear("b", level: 0.3, at: start + .milliseconds(500))
        #expect(levels.speaking == ["a", "b"])
        levels.hear("a", level: 0, at: start + .milliseconds(699))
        #expect(levels.speaking == ["a", "b"])
        levels.hear("a", level: 0, at: start + .milliseconds(700))
        #expect(levels.speaking == ["b"])
    }

    @Test func 关麦立即移除且人多时放慢() {
        var levels = SpeakerLevels()
        levels.hear("a", level: 1, at: start)
        levels.silence("a")
        #expect(levels.speaking.isEmpty)
        #expect(SpeakerLevels.interval(2) == .milliseconds(250))
        #expect(SpeakerLevels.interval(40) == .seconds(1))
    }
}
