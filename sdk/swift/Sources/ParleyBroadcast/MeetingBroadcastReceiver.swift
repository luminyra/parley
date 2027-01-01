import CoreGraphics
import CoreVideo
import Darwin
import Foundation
import ImageIO

/// 接收同一 App Group 内 Broadcast Upload Extension 发送的画面。回调在专用串行队列上执行。
@MainActor public final class MeetingBroadcastReceiver {
    private let url: URL
    private var session: BroadcastSession?

    public init(appGroup: String) throws { url = try BroadcastSocket.location(appGroup) }

    public func start(onFrame: @escaping @Sendable (CVPixelBuffer, Int, Int64) -> Void,
                      onStop: @escaping @Sendable () -> Void) throws {
        guard session == nil else { throw BroadcastSocket.failure("广播接收器已在使用") }
        let current = try BroadcastSession(url: url)
        session = current
        DispatchQueue(label: "dev.luminyra.parley.broadcast.receive").async {
            current.receive(onFrame: onFrame, onStop: onStop)
        }
    }

    public func stop() { session?.stop(); session = nil }
    deinit { session?.stop() }
}

private final class BroadcastSession: @unchecked Sendable {
    private let url: URL
    private let listener: Int32
    private let ownership: Int32
    private let lock = NSLock()
    private var active = true
    private var peer: Int32 = -1

    init(url: URL) throws {
        self.url = url
        let listener = try BroadcastSocket.openStream()
        let owner = Darwin.open(url.path + ".lock", O_CREAT | O_RDWR | O_CLOEXEC, 0o600)
        guard owner >= 0, flock(owner, LOCK_EX | LOCK_NB) == 0 else {
            Darwin.close(listener); if owner >= 0 { Darwin.close(owner) }; throw BroadcastSocket.failure("广播接收器已被占用")
        }
        do {
            unlink(url.path)
            try BroadcastSocket.address(url) { Darwin.bind(listener, $0, $1) }
            guard chmod(url.path, 0o600) == 0, Darwin.listen(listener, 1) == 0,
                  fcntl(listener, F_SETFL, O_NONBLOCK) == 0 else { throw BroadcastSocket.failure("无法监听广播扩展") }
        } catch {
            unlink(url.path); Darwin.close(listener); Darwin.close(owner); throw error
        }
        self.listener = listener; ownership = owner
    }

    func stop() {
        lock.withLock {
            guard active else { return }; active = false
            if peer >= 0 { shutdown(peer, SHUT_RDWR) }
            unlink(url.path); Darwin.close(ownership)
        }
    }

    func receive(onFrame: @Sendable (CVPixelBuffer, Int, Int64) -> Void, onStop: @Sendable () -> Void) {
        defer { stop(); Darwin.close(listener) }
        var watch = pollfd(fd: listener, events: Int16(POLLIN), revents: 0)
        while lock.withLock({ active }) {
            let ready = Darwin.poll(&watch, 1, 250)
            if ready == 0 || (ready < 0 && errno == EINTR) { continue }
            guard ready > 0 else { break }
            let fd = accept(listener, nil, nil)
            if fd < 0 && (errno == EINTR || errno == EAGAIN) { continue }
            guard fd >= 0 else { break }
            defer { lock.withLock { peer = -1; Darwin.close(fd) } }
            guard lock.withLock({ if !active { return false }; peer = fd; return true }),
                  fcntl(fd, F_SETFL, 0) == 0 else { break }
            while let header = BroadcastSocket.receive(16, from: fd) {
                let (size, rotation, timestamp) = header.withUnsafeBytes { b in
                    (UInt32(bigEndian: b.loadUnaligned(as: UInt32.self)),
                     UInt32(bigEndian: b.loadUnaligned(fromByteOffset: 4, as: UInt32.self)),
                     Int64(bigEndian: b.loadUnaligned(fromByteOffset: 8, as: Int64.self)))
                }
                guard size > 0, size <= UInt32(BroadcastSocket.maxFrame), [0, 90, 180, 270].contains(rotation), timestamp >= 0,
                      let data = BroadcastSocket.receive(Int(size), from: fd),
                      let buffer = autoreleasepool(invoking: { Self.decode(data) }), lock.withLock({ active }) else { break }
                onFrame(buffer, Int(rotation), timestamp)
            }
            break
        }
        if lock.withLock({ active }) { onStop() }
    }

    /// 共享别的 App 时宿主在后台，系统不让后台用 GPU，所以只用 CPU 画。
    private static func decode(_ data: Data) -> CVPixelBuffer? {
        guard let src = CGImageSourceCreateWithData(data as CFData, nil),
              let props = CGImageSourceCopyPropertiesAtIndex(src, 0, nil) as? [CFString: Any],
              let width = props[kCGImagePropertyPixelWidth] as? Int, let height = props[kCGImagePropertyPixelHeight] as? Int,
              (1...BroadcastSocket.maxEdge).contains(width), (1...BroadcastSocket.maxEdge).contains(height),
              let image = CGImageSourceCreateImageAtIndex(src, 0, nil) else { return nil }
        var buffer: CVPixelBuffer?
        let attrs = [kCVPixelBufferIOSurfacePropertiesKey as String: [:] as [String: Any]] as CFDictionary
        guard CVPixelBufferCreate(nil, width, height, kCVPixelFormatType_32BGRA, attrs, &buffer) == kCVReturnSuccess, let buffer else { return nil }
        CVPixelBufferLockBaseAddress(buffer, [])
        defer { CVPixelBufferUnlockBaseAddress(buffer, []) }
        guard let context = CGContext(
            data: CVPixelBufferGetBaseAddress(buffer), width: width, height: height, bitsPerComponent: 8,
            bytesPerRow: CVPixelBufferGetBytesPerRow(buffer), space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGBitmapInfo.byteOrder32Little.rawValue | CGImageAlphaInfo.noneSkipFirst.rawValue) else { return nil }
        context.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
        return buffer
    }
}
