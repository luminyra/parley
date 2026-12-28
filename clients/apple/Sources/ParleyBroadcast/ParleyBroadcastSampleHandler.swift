#if os(iOS) && !targetEnvironment(macCatalyst)
import CoreImage
import CoreMedia
import CoreVideo
import Darwin
import Foundation
import ImageIO
import ReplayKit
import UniformTypeIdentifiers

/// 宿主的 Broadcast Upload Extension 继承此类，并在扩展 Info.plist 中声明 ParleyAppGroup。
open class ParleyBroadcastSampleHandler: RPBroadcastSampleHandler, @unchecked Sendable {
    private let queue = DispatchQueue(label: "dev.luminyra.parley.broadcast.send")
    private let context = CIContext(options: [.cacheIntermediates: false])
    private var fd: Int32 = -1
    private var timer: DispatchSourceTimer?
    private var lastFrame: UInt64 = 0

    public override func broadcastStarted(withSetupInfo setupInfo: [String: NSObject]?) {
        queue.sync {
            do {
                guard let group = Bundle.main.object(forInfoDictionaryKey: "ParleyAppGroup") as? String else {
                    throw BroadcastSocket.failure("缺少扩展的 ParleyAppGroup 配置")
                }
                let url = try BroadcastSocket.location(group)
                fd = try BroadcastSocket.openStream()
                var timeout = timeval(tv_sec: 1, tv_usec: 0)
                guard setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &timeout, socklen_t(MemoryLayout.size(ofValue: timeout))) == 0 else {
                    throw BroadcastSocket.failure("无法配置扩展发送超时")
                }
                try BroadcastSocket.address(url) { Darwin.connect(self.fd, $0, $1) }
                // 暂停或画面静止时也能发现宿主已经结束共享。
                let watch = DispatchSource.makeTimerSource(queue: queue)
                watch.schedule(deadline: .now() + 1, repeating: 1)
                watch.setEventHandler { [weak self] in self?.checkHost() }
                timer = watch; watch.resume()
            } catch { finish(error) }
        }
    }

    public override func processSampleBuffer(_ sampleBuffer: CMSampleBuffer, with sampleBufferType: RPSampleBufferType) {
        guard sampleBufferType == .video, let pixel = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        queue.sync {
            let now = DispatchTime.now().uptimeNanoseconds
            guard fd >= 0, now - lastFrame >= 100_000_000 else { return }; lastFrame = now
            autoreleasepool {
                let input = CIImage(cvPixelBuffer: pixel)
                let scale = min(1, CGFloat(BroadcastSocket.maxEdge) / max(input.extent.width, input.extent.height))
                let image = input.transformed(by: CGAffineTransform(scaleX: scale, y: scale))
                let bounds = CGRect(x: 0, y: 0, width: min(CGFloat(BroadcastSocket.maxEdge), image.extent.width.rounded(.down)),
                                    height: min(CGFloat(BroadcastSocket.maxEdge), image.extent.height.rounded(.down)))
                guard !bounds.isEmpty, let cg = context.createCGImage(image, from: bounds) else { return }
                let output = NSMutableData()
                guard let dest = CGImageDestinationCreateWithData(output as CFMutableData, UTType.jpeg.identifier as CFString, 1, nil) else { return }
                CGImageDestinationAddImage(dest, cg, [kCGImageDestinationLossyCompressionQuality: 0.70] as CFDictionary)
                guard CGImageDestinationFinalize(dest), (1...BroadcastSocket.maxFrame).contains(output.length) else { return }
                let orientation = CMGetAttachment(sampleBuffer, key: RPVideoSampleOrientationKey as CFString, attachmentModeOut: nil) as? NSNumber
                let degrees: UInt32
                switch orientation.flatMap({ CGImagePropertyOrientation(rawValue: $0.uint32Value) }) {
                case .left, .leftMirrored: degrees = 270
                case .right, .rightMirrored: degrees = 90
                case .down, .downMirrored: degrees = 180
                default: degrees = 0
                }
                var size = UInt32(output.length).bigEndian, rotation = degrees.bigEndian
                var time = Int64(now).bigEndian
                var packet = Data(capacity: 16 + output.length)
                withUnsafeBytes(of: &size) { packet.append(contentsOf: $0) }
                withUnsafeBytes(of: &rotation) { packet.append(contentsOf: $0) }
                withUnsafeBytes(of: &time) { packet.append(contentsOf: $0) }
                packet.append(output as Data)
                if !BroadcastSocket.send(packet, to: fd) { finish(BroadcastSocket.failure("会议已停止接收屏幕画面")) }
            }
        }
    }

    public override func broadcastFinished() { queue.sync { releaseSocket() } }

    private func checkHost() {
        guard fd >= 0 else { return }
        var byte: UInt8 = 0
        let n = Darwin.recv(fd, &byte, 1, MSG_DONTWAIT)
        if n >= 0 || (errno != EAGAIN && errno != EINTR) { finish(BroadcastSocket.failure("会议已结束屏幕共享")) }
    }

    private func finish(_ error: Error) { releaseSocket(); finishBroadcastWithError(error) }
    private func releaseSocket() {
        timer?.cancel(); timer = nil
        if fd >= 0 { Darwin.close(fd); fd = -1 }
    }
}
#endif
