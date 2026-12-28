import Darwin
import Foundation

enum BroadcastSocket {
    // 只在共享沙箱内交换帧。锁文件不删除，确保所有进程始终锁同一个 inode。
    static func location(_ group: String) throws -> URL {
        guard !group.isEmpty, let dir = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group) else {
            throw failure("无法访问广播 App Group")
        }
        return dir.appendingPathComponent("prtc.sock")
    }

    static func failure(_ message: String) -> NSError {
        NSError(domain: "ParleyBroadcast", code: 1, userInfo: [NSLocalizedDescriptionKey: message])
    }

    static func address(_ url: URL, _ operation: (UnsafePointer<sockaddr>, socklen_t) -> Int32) throws {
        var address = sockaddr_un()
        let bytes = Array(url.path.utf8CString)
        guard bytes.count <= MemoryLayout.size(ofValue: address.sun_path) else { throw failure("广播套接字路径过长") }
        address.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &address.sun_path) { dst in bytes.withUnsafeBytes { dst.copyBytes(from: $0) } }
        let length = socklen_t(MemoryLayout<sockaddr_un>.size)
        address.sun_len = UInt8(length)
        let result = withUnsafePointer(to: &address) { p in p.withMemoryRebound(to: sockaddr.self, capacity: 1) { operation($0, length) } }
        guard result == 0 else { throw failure("无法连接或监听广播套接字") }
    }

    static func openStream() throws -> Int32 {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw failure("无法创建广播套接字") }
        var one: Int32 = 1
        guard setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout.size(ofValue: one))) == 0 else {
            Darwin.close(fd); throw failure("无法配置广播套接字")
        }
        return fd
    }

    static let maxFrame = 2 * 1024 * 1024
    static let maxEdge = 1280

    static func send(_ data: Data, to fd: Int32) -> Bool {
        data.withUnsafeBytes { bytes in
            guard let ptr = bytes.baseAddress else { return false }
            var offset = 0
            while offset < bytes.count {
                let count = Darwin.send(fd, ptr.advanced(by: offset), bytes.count - offset, 0)
                if count < 0 && errno == EINTR { continue }
                guard count > 0 else { return false }
                offset += count
            }
            return true
        }
    }

    static func receive(_ count: Int, from fd: Int32) -> Data? {
        var data = Data(count: count)
        let complete = data.withUnsafeMutableBytes { bytes -> Bool in
            guard let ptr = bytes.baseAddress else { return false }
            var offset = 0
            while offset < count {
                let n = Darwin.recv(fd, ptr.advanced(by: offset), count - offset, 0)
                if n < 0 && errno == EINTR { continue }
                guard n > 0 else { return false }
                offset += n
            }
            return true
        }
        return complete ? data : nil
    }
}
