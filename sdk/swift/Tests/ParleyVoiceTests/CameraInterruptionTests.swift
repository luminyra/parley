import AVFoundation
import Testing
@testable import ParleyVoice

/// 只发通知，不打开摄像头。
@MainActor struct CameraInterruptionTests {
    @Test func 只转告本会话的中断且停止后不再通知() async throws {
        let capture = MeetingCapture(), session = AVCaptureSession(), other = AVCaptureSession()
        var seen: [Bool] = []
        capture.watchCamera(session) { seen.append($0) }
        let center = NotificationCenter.default
        center.post(name: AVCaptureSession.wasInterruptedNotification, object: other)
        center.post(name: AVCaptureSession.wasInterruptedNotification, object: session)
        center.post(name: AVCaptureSession.interruptionEndedNotification, object: session)
        try await until { seen.count == 2 }
        #expect(seen == [true, false] && !capture.cameraWorksInBackground)

        // 停止前已排队的通知也要丢弃。
        center.post(name: AVCaptureSession.wasInterruptedNotification, object: session)
        capture.stop()
        center.post(name: AVCaptureSession.interruptionEndedNotification, object: session)
        try await Task.sleep(for: .milliseconds(50))
        #expect(seen == [true, false])
    }
}
