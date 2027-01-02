@preconcurrency import AVFoundation
import ImageIO
@preconcurrency import ReplayKit
@preconcurrency import WebRTC

/// ReplayKit 和广播扩展都在非主线程送帧。停止后丢弃已排队及迟到的帧。
private final class ScreenFrames: @unchecked Sendable {
    private let lock = NSLock()
    private var open = true
    private let source: RTCVideoSource
    private let capturer: RTCVideoCapturer

    init(_ source: RTCVideoSource) {
        self.source = source
        capturer = RTCVideoCapturer(delegate: source)
    }

    func close() { lock.withLock { open = false } }

    func push(_ pixel: CVPixelBuffer, rotation: Int, nanoseconds: Int64) {
        guard let orientation = RTCVideoRotation(rawValue: rotation) else { return }
        lock.withLock {
            guard open else { return }
            let frame = RTCVideoFrame(buffer: RTCCVPixelBuffer(pixelBuffer: pixel), rotation: orientation, timeStampNs: nanoseconds)
            source.capturer(capturer, didCapture: frame)
        }
    }

    func push(_ sample: CMSampleBuffer) {
        guard CMSampleBufferDataIsReady(sample), let pixel = CMSampleBufferGetImageBuffer(sample) else { return }
        let timestamp = CMSampleBufferGetPresentationTimeStamp(sample)
        guard timestamp.isNumeric else { return }
        let value = CMGetAttachment(sample, key: RPVideoSampleOrientationKey as CFString, attachmentModeOut: nil) as? NSNumber
        let angle: Int
        switch CGImagePropertyOrientation(rawValue: value?.uint32Value ?? 1) {
        case .right, .rightMirrored: angle = 90
        case .down, .downMirrored: angle = 180
        case .left, .leftMirrored: angle = 270
        default: angle = 0
        }
        push(pixel, rotation: angle, nanoseconds: CMTimeConvertScale(timestamp, timescale: 1_000_000_000, method: .default).value)
    }
}

@MainActor final class MeetingCapture {
    private var camera: RTCCameraVideoCapturer?
    private var cameraRunning = false
    private var cameraWatch: [any NSObjectProtocol] = []
    private var frames: ScreenFrames?
    private var broadcast: MeetingBroadcastReceiver?
    private var stopped = false
    // ReplayKit 是进程级单例。系统授权对话框返回前也要保留所有者，避免停到后一场采集。
    private static var recorderOwner: MeetingCapture?
    private var recording = false
    private var recordingWatch: Task<Void, Never>?

    /// 采集开始后才可能为 true。系统收回支持时，会话的开关会自己变回 false。
    var cameraWorksInBackground: Bool {
        #if os(iOS) && !targetEnvironment(macCatalyst)
        cameraRunning && camera?.captureSession.isMultitaskingCameraAccessEnabled == true
        #else
        false
        #endif
    }

    func startCamera(_ source: RTCVideoSource, interrupted: @escaping @MainActor @Sendable (Bool) -> Void) async throws {
        try Task.checkCancellation()
        guard !stopped else { throw CancellationError() }
        guard await AVCaptureDevice.requestAccess(for: .video) else { throw MeetingError.permissionDenied }
        try Task.checkCancellation()
        guard !stopped else { throw CancellationError() }
        let devices = RTCCameraVideoCapturer.captureDevices()
        guard let device = devices.first(where: { $0.position == .front }) ?? devices.first else { throw MeetingError.unavailable }
        let formats = RTCCameraVideoCapturer.supportedFormats(for: device)
        func distance(_ f: AVCaptureDevice.Format) -> Int {
            let d = CMVideoFormatDescriptionGetDimensions(f.formatDescription)
            return abs(Int(d.width) - 640) + abs(Int(d.height) - 480)
        }
        guard let format = formats.min(by: { distance($0) < distance($1) }),
              let range = format.videoSupportedFrameRateRanges.first else { throw MeetingError.unavailable }
        let fps = max(1, Int(min(range.maxFrameRate, max(24, range.minFrameRate))))
        let camera = RTCCameraVideoCapturer(delegate: source)
        self.camera = camera
        #if os(iOS) && !targetEnvironment(macCatalyst)
        // 只能在会话运行前设置。宿主的 UIBackgroundModes 含 voip 时系统才支持。
        if camera.captureSession.isMultitaskingCameraAccessSupported { camera.captureSession.isMultitaskingCameraAccessEnabled = true }
        #endif
        watchCamera(camera.captureSession, interrupted: interrupted)
        try await withCheckedThrowingContinuation { (done: CheckedContinuation<Void, any Error>) in
            camera.startCapture(with: device, format: format, fps: fps) { @Sendable error in
                if let error { done.resume(throwing: error) } else { done.resume() }
            }
        }
        if stopped { await camera.stopCapture(); throw CancellationError() }
        cameraRunning = true
    }

    /// 只转告宿主。中断结束后系统会自己恢复会话，WebRTC 的采集器也不会因中断停止。
    func watchCamera(_ session: AVCaptureSession, interrupted: @escaping @MainActor @Sendable (Bool) -> Void) {
        for (name, value) in [(AVCaptureSession.wasInterruptedNotification, true), (AVCaptureSession.interruptionEndedNotification, false)] {
            cameraWatch.append(NotificationCenter.default.addObserver(forName: name, object: session, queue: nil) { [weak self] _ in
                // 主队列保证先后顺序。停止后丢弃已排队的通知。
                DispatchQueue.main.async { if let self, !self.stopped { interrupted(value) } }
            })
        }
    }

    func usesReceiver(_ receiver: MeetingBroadcastReceiver?) -> Bool { broadcast === receiver }

    /// 同步完成 socket 监听。宿主随后即可打开广播选择器。
    func startBroadcast(_ source: RTCVideoSource, receiver: MeetingBroadcastReceiver, failed: @escaping @MainActor @Sendable () -> Void) throws {
        guard !stopped else { throw CancellationError() }
        let frames = ScreenFrames(source)
        try receiver.start(onFrame: { frames.push($0, rotation: $1, nanoseconds: $2) }, onStop: { Task { @MainActor in failed() } })
        self.frames = frames
        broadcast = receiver
    }

    func startScreen(_ source: RTCVideoSource, failed: @escaping @MainActor @Sendable () -> Void) async throws {
        try Task.checkCancellation()
        guard !stopped else { throw CancellationError() }
        let recorder = RPScreenRecorder.shared()
        // 系统交还上一次采集要一点时间。刚停下就重新共享时等它放手，最多 2 秒。
        for _ in 0..<20 where Self.recorderOwner?.stopped == true { try await Task.sleep(for: .milliseconds(100)) }
        guard !stopped else { throw CancellationError() }
        guard Self.recorderOwner == nil, recorder.isAvailable, !recorder.isRecording else { throw MeetingError.unavailable }
        let frames = ScreenFrames(source)
        self.frames = frames
        Self.recorderOwner = self
        recorder.isMicrophoneEnabled = false
        recorder.isCameraEnabled = false
        do {
            try await withCheckedThrowingContinuation { (done: CheckedContinuation<Void, any Error>) in
                let consume: @Sendable (CMSampleBuffer, RPSampleBufferType, (any Error)?) -> Void = { sample, type, error in
                    if error != nil { Task { @MainActor in failed() }; return }
                    if type == .video { frames.push(sample) }
                }
                recorder.startCapture(handler: consume) { @Sendable error in
                    if let error { done.resume(throwing: error) } else { done.resume() }
                }
            }
        } catch {
            if Self.recorderOwner === self { Self.recorderOwner = nil }
            throw error
        }
        recording = true
        if stopped { stopRecorder(); throw CancellationError() }
        // 用户可通过系统控件停止录制，此时不一定再收到带错误的视频帧。
        recordingWatch = Task { [weak self] in
            while (try? await Task.sleep(for: .seconds(1))) != nil {
                guard let self, !stopped else { return }
                if !recorder.isRecording { failed(); return }
            }
        }
    }

    private func stopRecorder() {
        guard recording, Self.recorderOwner === self else { return }
        recording = false
        recordingWatch?.cancel(); recordingWatch = nil
        guard RPScreenRecorder.shared().isRecording else { Self.recorderOwner = nil; return }
        RPScreenRecorder.shared().stopCapture { @Sendable [self] _ in
            Task { @MainActor in if Self.recorderOwner === self { Self.recorderOwner = nil } }
        }
    }

    func stop() {
        guard !stopped else { return }
        stopped = true
        frames?.close(); frames = nil
        broadcast?.stop(); broadcast = nil
        cameraWatch.forEach(NotificationCenter.default.removeObserver); cameraWatch = []
        camera?.stopCapture(); camera = nil; cameraRunning = false
        stopRecorder()
    }
}
