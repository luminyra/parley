# Changelog

## [Unreleased]

### Added

- `/console/mcp` serves the operator API as MCP tools, for an AI that works as the operator who signed it in: the same token, roles and delegated apps. It is there whenever the operator API is. A change of the settings made this way has `via` with the name of the MCP client, in `changes` of `GET /v1/admin/settings` and in `SettingsChange` of `sdk/go/admin`. Run `parley migrate` before updating the control plane.
- The log has each change that an operator makes, with the operator, the route, the outcome and, for one made by an AI, the MCP client.
- The meeting clients report who is speaking, by participant `sid` and including yourself: `onSpeaking` in `joinMeeting`, `MeetingCall.onSpeaking` and `speaking` in Swift, and `NativeMeetingState.speaking` in Kotlin. They read the audio levels that WebRTC already measures, and only while somebody listens. A browser that does not report levels never makes anybody speak.
- The Swift SDK lets the camera of a meeting run while the app is not in front, where the system supports it. That takes `voip` in the `UIBackgroundModes` of the app, and in the background a Picture in Picture window for the video call. `MeetingCall.cameraWorksInBackground` tells whether the system allows it for the running camera, and `MeetingCall.onCameraInterrupted` when the system stops and resumes the camera. The track stays published meanwhile.
- An application can have what is said in a managed meeting delivered to it, for a transcript: `POST /v1/backend/sessions/{sid}/speech` with `{"on":true}`. The RTC node sends the speech of each person, cut at pauses, as Ogg Opus files to `PARLEY_RTC_SPEECH_URL` with `PARLEY_RTC_SPEECH_KEY`, and says when a meeting has no more. It keeps speech in memory only, up to 16 MiB for each room and 64 MiB in all. Without both variables it records nothing, and the request fails with `PARLEY_SPEECH_UNSUPPORTED`. Run `parley migrate` before updating the control plane, and update the RTC nodes as well.

### Fixed

- Android phones with a hardware VP8 encoder send both video layers. The hardware encoder made a single picture at full size and sent it as the low layer, so the high layer never existed. The Kotlin SDK now uses the built-in encoder, as the Swift SDK does.
- The Kotlin SDK no longer limits the low video layer to 10 frames a second. WebRTC needs equal frame rates to make both layers with one encoder. The limit on its bitrate stays.
- The iPhone app draws the frames from the broadcast extension on the CPU. It is in the background while another app is shared, and iOS refuses GPU work there.
- Sharing the screen of an iPhone app again right after stopping waits up to 2 seconds for the system to release the last recording, instead of failing.

## [0.5.0, sdk/go 0.2.0, sdk/kotlin 0.1.1, sdk/swift 0.1.1] - 2027-01-01

Released as `v0.5.0`, `sdk/go/v0.2.0`, `sdk/kotlin/v0.1.1` and `sdk/swift/v0.1.1`.

Run `parley migrate` before updating the control plane. RTC nodes need no update for the settings.

### Added

- Operators set how many people a meeting of an app may have, 2 to 100, and how many invitations each meeting may make, 1 to 500, with `GET` and `POST /v1/admin/settings`. Changing them takes the role `parley_settings` besides `parley_admin`, and each change is recorded with the operator, the time and the values. The defaults are the limits from before, 100 and 500. They hold for new meetings: one that exists keeps its seats, and only the limit on invitations holds for it too.
- The Go package `sdk/go/admin` has `Settings` and `UpdateSettings`.

### Changed

- Creating a meeting with a `capacity` above the limit of its app fails with `PARLEY_QUOTA_EXCEEDED`. Above 100 it stays `PARLEY_INVALID_ARGUMENT`.

### Fixed

- The Swift and Kotlin SDKs reach `turns:` relays whose certificate comes from an authority that WebRTC does not ship, such as Let's Encrypt. The system verifies the chain and the host name first, and WebRTC then accepts only that certificate.
- The Swift and Kotlin SDKs no longer wait for network interfaces that lead nowhere. They stop gathering candidates 200 ms after the first relay address, or after 3 seconds.

## [0.4.3] - 2027-01-01

Released as `v0.4.3`.

### Fixed

- Limit the STUN packets that each media connection handles to 2000 a second from its peer, and as many from addresses not seen before. A participant could keep a CPU core busy with them.

## [0.4.2] - 2027-01-01

Released as `v0.4.2`.

### Fixed

- Bound the packets that a media connection has waiting on the shared port of `PARLEY_RTC_UDP_PORT` to 512, or 256 KiB.
- Without a shared port, RTCP from other addresses no longer counts toward a connection's limit of 32 senders. It could keep the client's own RTCP from being read.
- Limit each media connection to 256 remote addresses. New addresses beyond that are ignored.

## [sdk/react 0.1.1] - 2026-12-31

Released as `sdk/react/v0.1.1`.

### Added

- The React package is on npm: `npm install @luminyra/parley-react`.
- Parley is under the MIT license.

## [0.4.1] - 2026-12-31

Released as `v0.4.1`.

### Fixed

- Limit the RTP and RTCP streams of each media connection, in calls and managed meetings, and close a connection that exceeds them. RTCP from more than 32 senders on one connection is ignored. Unread media is buffered up to 256 KiB per stream instead of 1 MB.
- Bound what a video subscription sends again after NACKs to half of what it sends, plus a burst of 256 KiB, and assume a round trip of at least 20 ms.

## [0.4.0] - 2026-12-31

Released as `v0.4.0`.

Update the RTC nodes first, then run `parley migrate` and update the control plane.

### Dependencies

- Require `ward/sdk v0.15.0`.

### Added

- Move open sessions off an RTC node that has been unreachable for `PARLEY_RTC_LOST_AFTER` (30s by default, 0 disables it) when another node has room. A media epoch keeps the old node from serving a moved session if it comes back.
- Place rooms on the node with the most free seats and reserve their full capacity. Creating a meeting returns `503 PARLEY_NO_CAPACITY` when no node has room. `PARLEY_RTC_NODE_CAPACITY` overrides the limit a node reports.
- A managed meeting survives a broken signaling connection. For 20 seconds the node keeps the seat and the media connections, and the web client continues on a new socket without a ticket. Clients opt in when they join; the Apple and Android clients do not yet.
- `PARLEY_RTC_DRAIN_WAIT` lets a stopping RTC node wait for its rooms to end while it takes no new ones. `POST /v1/status` on the private listener reports the rooms in use. The control plane moves unused rooms to other nodes.
- A Makefile, a Dockerfile for both services, and CI on pushes and pull requests.
- `PARLEY_RTC_NODE_KEYS` gives an RTC node a control key of its own. The other nodes keep using `PARLEY_RTC_KEY`.
- `PARLEY_RTC_TRUSTED_PROXIES` lists the proxies whose forwarded client addresses an RTC node accepts.

### Changed

- Refuse plain HTTP to an RTC node at a public address. Loopback and private addresses still work, also through a name. `PARLEY_RTC_ALLOW_PUBLIC_HTTP=true` restores the old behaviour.

### Fixed

- Call RTC nodes outside database transactions and discard the result if the session changed meanwhile.
- Give each RTC node its own background workers, backoff and circuit breaker, so that a lost node no longer delays the others.
- Keep unauthenticated signaling connections out of the seat limit, with their own bounds per node and per client address and a 5 second deadline.
- Limit the retransmission history of a video subscription to 2 seconds. A room with 900 subscriptions used up a 1.5 GiB node within about a minute.

## [sdk 0.2.0] - 2026-12-31

Released as `sdk/v0.2.0`.

### Added

- sdk: `sdk/admin` calls parley's operator API with the operator's Ward access token: overview, sessions, people and presence, links between room identities and Ward users, and enrollment.

## [0.3.0] - 2026-12-30

Released as `v0.3.0`.

### Added

- Pin rooms to a persisted RTC node, route media requests by alias and drain nodes without moving existing sessions.

## [0.2.0] - 2026-12-30

Released as `v0.2.0`.

### Added

- Support a shared RTC UDP port with `PARLEY_RTC_UDP_PORT` and validate startup settings.
- Track database migrations through Cask with support for existing tables.

### Changed

- Centralize signaling and tighten Ward, HTTP and media response handling.

## [0.1.1, sdk 0.1.1] - 2026-12-29

Released as `v0.1.1`, `sdk/v0.1.1`.

### Dependencies

- [`parley`](https://github.com/luminyra/parley/compare/v0.1.0...v0.1.1) updates its Go module dependencies, including `seal v0.11.0`, `ward/sdk v0.12.0`.
- [`sdk`](https://github.com/luminyra/parley/compare/sdk/v0.1.0...sdk/v0.1.1) updates its Go module dependencies, including `conc v0.6.0`, `disc v0.6.0`, `resil v0.8.1`.

## v0.1.0 · 2026-12-29

- 交付原生 RTC 节点、双人访客语音和最多 100 席的受管音视频会议，支持麦克风、摄像头和屏幕共享。
- Go API 和后端 SDK 分别使用 `api/v0.1.0` 和 `sdk/v0.1.0`。SwiftPM 使用根标签，React 和 Android 可从源码打包。
- 升级旧服务前先备份数据库、排空在途会议并升级客户端。旧票与新协议不兼容。公网质量和真机互通仍需在目标环境验收。
