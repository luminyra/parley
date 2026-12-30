import Testing
@testable import ParleyVoice

struct AutomaticVideoLayerTests {
    private let start = VideoReception(packets: 0, lost: 0, frames: 0, freezes: 0, ssrc: "a")
    private let loss = VideoReception(packets: 92, lost: 8, frames: 1, freezes: 0, ssrc: "a")
    private let good = VideoReception(packets: 93, lost: 7, frames: 1, freezes: 0, ssrc: "a")

    private func check(_ value: Bool, sourceLocation: SourceLocation = #_sourceLocation) {
        #expect(value, sourceLocation: sourceLocation)
    }

    @Test func 探高失败后延长健康窗口且稳定后恢复() {
        var policy = AutomaticVideoLayer()
        func windows(_ sample: VideoReception, _ count: Int, changesAtEnd: Bool) {
            for i in 1...count {
                let changed = policy.observe(previous: start, current: sample, screen: false)
                #expect(changed == (i == count && changesAtEnd))
            }
        }
        check(!policy.failedProbe())
        windows(loss, 2, changesAtEnd: true)
        windows(good, 8, changesAtEnd: true)
        check(policy.failedProbe())
        #expect(policy.target == .low)
        windows(good, 16, changesAtEnd: true)
        windows(loss, 2, changesAtEnd: true)
        windows(good, 32, changesAtEnd: true)
        check(policy.failedProbe())
        windows(good, 32, changesAtEnd: true)
        windows(good, 8, changesAtEnd: false)
        check(!policy.failedProbe())
        windows(loss, 2, changesAtEnd: true)
        windows(good, 8, changesAtEnd: true)
    }

    @Test func 静止共享屏幕与断流摄像头分开处理() {
        var policy = AutomaticVideoLayer()
        for _ in 0..<10 { check(!policy.observe(previous: start, current: start, screen: true)) }
        check(!policy.observe(previous: start, current: start, screen: false))
        let other = VideoReception(packets: 0, lost: 0, frames: 0, freezes: 0, ssrc: "b")
        check(!policy.observe(previous: start, current: other, screen: false))
        check(!policy.observe(previous: start, current: start, screen: false))
        check(!policy.observe(previous: good, current: start, screen: false))
        check(!policy.observe(previous: start, current: start, screen: false))
        check(policy.observe(previous: start, current: start, screen: false))
        #expect(policy.target == .low)
    }

    @Test func 有包无帧时根据来源和冻结统计判断() {
        let a = VideoReception(packets: 10, lost: 0, frames: 3, freezes: 0, ssrc: "a")
        let b = VideoReception(packets: 20, lost: 0, frames: 3, freezes: 0, ssrc: "a")
        let c = VideoReception(packets: 30, lost: 0, frames: 3, freezes: 0, ssrc: "a")
        var camera = AutomaticVideoLayer(), screen = AutomaticVideoLayer()
        check(!camera.observe(previous: a, current: b, screen: false))
        check(camera.observe(previous: b, current: c, screen: false))
        check(!screen.observe(previous: a, current: b, screen: true))
        check(!screen.observe(previous: b, current: c, screen: true))
        let freeze = VideoReception(packets: 40, lost: 0, frames: 3, freezes: 1, ssrc: "a")
        var longer = freeze; longer.freezeDuration = 1
        check(!screen.observe(previous: c, current: freeze, screen: true))
        check(screen.observe(previous: freeze, current: longer, screen: true))
    }
}
