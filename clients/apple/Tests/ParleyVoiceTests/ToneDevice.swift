import AudioToolbox
import Foundation
@preconcurrency import WebRTC

/// 合成的声音设备：麦克风送出固定频率的纯音，扬声器收到的只拿来量频率。不碰真实麦克风，也不出声。
final class ToneDevice: NSObject, RTCAudioDevice, @unchecked Sendable {
    private static let rate = 48000.0
    private static let frames = 480
    private let tone: Double
    private let lock = NSLock()
    private var delegate: (any RTCAudioDeviceDelegate)?
    private var thread: Thread?
    private var recording = false, playing = false
    private var heard: [Int16] = []

    init(tone: Double) { self.tone = tone }

    /// 最近 0.2 秒里这个频率占总能量的比例，纯音接近 1。
    func share(of hz: Double) -> Double {
        let samples = lock.withLock { heard }
        guard samples.count >= 9600 else { return 0 }
        var (re, im, energy) = (0.0, 0.0, 0.0)
        for (i, sample) in samples.enumerated() {
            let x = Double(sample), angle = 2 * .pi * hz * Double(i) / Self.rate
            re += x * cos(angle)
            im += x * sin(angle)
            energy += x * x
        }
        guard energy / Double(samples.count) > 100 * 100 else { return 0 }
        return 2 * (re * re + im * im) / (Double(samples.count) * energy)
    }

    var running: Bool { lock.withLock { recording || playing } }

    private func loop() {
        var sent = 0
        var input = [Int16](repeating: 0, count: Self.frames), output = input
        var next = ContinuousClock.now
        while true {
            let (delegate, record, play) = lock.withLock { (self.delegate, recording, playing) }
            guard let delegate else { return }
            var flags = AudioUnitRenderActionFlags()
            var time = AudioTimeStamp()
            time.mSampleTime = Double(sent)
            time.mHostTime = mach_absolute_time()
            time.mFlags = [.sampleTimeValid, .hostTimeValid]
            if record {
                for i in 0..<Self.frames { input[i] = Int16(9000 * sin(2 * .pi * tone * Double(sent + i) / Self.rate)) }
                input.withUnsafeMutableBytes { bytes in
                    var list = Self.list(bytes)
                    _ = delegate.deliverRecordedData(&flags, &time, 1, UInt32(Self.frames), &list, nil, nil)
                }
            }
            if play {
                output.withUnsafeMutableBytes { bytes in
                    var list = Self.list(bytes)
                    _ = delegate.getPlayoutData(&flags, &time, 0, UInt32(Self.frames), &list)
                }
                lock.withLock { heard = (heard + output).suffix(9600) }
            }
            sent += Self.frames
            next += .milliseconds(10)
            let wait = ContinuousClock.now.duration(to: next)
            if wait > .zero { Thread.sleep(forTimeInterval: wait / .seconds(1)) }
        }
    }

    private static func list(_ bytes: UnsafeMutableRawBufferPointer) -> AudioBufferList {
        AudioBufferList(mNumberBuffers: 1, mBuffers: AudioBuffer(mNumberChannels: 1, mDataByteSize: UInt32(bytes.count),
                                                                mData: bytes.baseAddress))
    }

    var deviceInputSampleRate: Double { Self.rate }
    var inputIOBufferDuration: TimeInterval { 0.01 }
    var inputNumberOfChannels: Int { 1 }
    var inputLatency: TimeInterval { 0 }
    var deviceOutputSampleRate: Double { Self.rate }
    var outputIOBufferDuration: TimeInterval { 0.01 }
    var outputNumberOfChannels: Int { 1 }
    var outputLatency: TimeInterval { 0 }

    var isInitialized: Bool { lock.withLock { delegate != nil } }
    func initialize(with delegate: any RTCAudioDeviceDelegate) -> Bool {
        lock.withLock { self.delegate = delegate }
        let thread = Thread { [weak self] in self?.loop() }
        thread.qualityOfService = .userInteractive
        thread.start()
        return true
    }
    func terminateDevice() -> Bool {
        lock.withLock { (delegate, recording, playing) = (nil, false, false) }
        return true
    }

    var isPlayoutInitialized: Bool { true }
    func initializePlayout() -> Bool { true }
    var isPlaying: Bool { lock.withLock { playing } }
    func startPlayout() -> Bool { lock.withLock { playing = true }; return true }
    func stopPlayout() -> Bool { lock.withLock { playing = false; heard = [] }; return true }
    var isRecordingInitialized: Bool { true }
    func initializeRecording() -> Bool { true }
    var isRecording: Bool { lock.withLock { recording } }
    func startRecording() -> Bool { lock.withLock { recording = true }; return true }
    func stopRecording() -> Bool { lock.withLock { recording = false }; return true }
}
