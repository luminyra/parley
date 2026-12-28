# iOS 跨应用屏幕共享

`MeetingCall.publish(.screen)` 可用 ReplayKit 捕获当前 App。若要展示其他 App 的画面，宿主需要嵌入 Broadcast Upload Extension，启用相同 App Group，并让用户从系统广播选择器开始共享。此实现适用于 iPhone / iPad。没有广播 App 或系统音频，也不需要在扩展里建立 WebRTC 连接。

1. 在 Xcode 给主 App 和 Broadcast Upload Extension 添加同一 App Group entitlement，并在各自 provisioning profile 中启用。扩展选 Sample Buffer 模式（`RPBroadcastProcessModeSampleBuffer`）。保留模板中的扩展点 `com.apple.broadcast-services-upload`、principal class 和嵌入关系。
2. 主 App 链接 `ParleyVoice`。扩展仅链接 SwiftPM 产品 `ParleyBroadcast`，在扩展 Info.plist 顶层加入字符串 `ParleyAppGroup`，值为同一个组标识。扩展入口可以直接写成：

   ```swift
   import ParleyBroadcast
   final class SampleHandler: ParleyBroadcastSampleHandler, @unchecked Sendable {}
   ```

3. 已经加入视频会议后，由用户选择“共享整个屏幕”，在主线程准备接收器。界面展示系统选择器，让用户自己开始或取消。将 `preferredExtension` 替换为广播扩展的 **bundle ID**。

   ```swift
   import ParleyVoice
   import ReplayKit

   let receiver = try MeetingBroadcastReceiver(appGroup: "group.com.example.meet")
   try call.publish(.screen, broadcast: receiver)
   let picker = RPSystemBroadcastPickerView(frame: CGRect(x: 0, y: 0, width: 52, height: 52))
   picker.preferredExtension = "com.example.meet.BroadcastUpload"
   picker.showsMicrophoneButton = false
   // 将 picker 加入可见视图，由用户点按。不要模拟用户点击。
   ```

4. 只有系统广播扩展连接成功并送帧后才有屏幕内容。主 App 应提供“取消/停止共享”操作，调用 `call.unpublish(.screen)`；同样处理用户关闭选择界面的情况。系统停止广播或撤回权限时，扩展断开会停止 SDK 的屏幕发布，其他音视频轨继续运行。订阅端按 `.screen` 轨渲染画面。

画面以最长边约 1280 像素、最多每秒 10 帧的 JPEG 在同组沙箱的 Unix socket 中传输，主 App 解码后通过已有 VP8 轨发布。没有帧文件，也没有将入会票或应用密钥交给扩展。该路径依赖主 App 的媒体会话仍在运行。宿主应按实际通话场景配置后台音频；系统暂停或终止主 App 时，扩展不能替它维持推流。iOS 的 Unix socket 地址包括末尾零字节最多 104 字节。模拟器的 App Group 绝对路径可能超过此限制，SDK 会报告“广播套接字路径过长”，此时请使用路径符合限制的真机联调。真机后台持续性、系统授权、扩展签名和画质尚未验收。
