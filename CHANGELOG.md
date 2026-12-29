# Changelog

## [Unreleased]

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
