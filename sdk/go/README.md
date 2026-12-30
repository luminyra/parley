# Parley Go SDK · 仅限可信业务后端

Go 1.27+。模块为 `github.com/luminyra/parley/sdk/go`（包名 `parley`）；请求和响应来自独立的 `github.com/luminyra/parley/api/gen/go/parley/v1`。业务项目不需要 Parley 服务端、数据库驱动或 WebRTC。

## 接入

安装带版本标签的 SDK 时，Go 会自动解析对应的 API 模块。

```sh
go get github.com/luminyra/parley/sdk/go@latest
```

如需联调本地源码，可在消费方的 `go.mod` 中将两个模块指向同一份 checkout。依赖模块的 `replace` 不会被继承。

```sh
go mod edit -replace github.com/luminyra/parley/sdk/go=/absolute/path/to/parley/sdk
go mod edit -replace github.com/luminyra/parley/api=/absolute/path/to/parley/api
```

```go
import (
    "context"
    "time"

    pb "github.com/luminyra/parley/api/gen/go/parley/v1"
    "github.com/luminyra/parley/sdk/go"
)

// key 从业务后端的密钥配置读取；verifiedOwner 来自服务端鉴权结果。
func create(ctx context.Context, client *parley.Client, requestID, verifiedOwner string) (*pb.Session, error) {
    ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
    defer cancel()
    return client.CreateMeeting(ctx, &pb.CreateMeetingRequest{
        RequestId: requestID, OwnerId: verifiedOwner, Title: "项目评审", Capacity: 2,
    })
}
```

进程启动时 `client, err := parley.Dial(parley.ClientConfig{Address: addr, Key: key})`；检查 `err` 后复用同一客户端，退出时 `client.Close()`。`Dial` 是惰性连接，不能用返回成功代替健康检查。默认 TLS；本机明文联调才设 `Insecure: true`。与其他中台一样，可通过 `parley.Connect(cfg, rpc.ClientOptions{...})` 配置自定义 CA、拦截器、统计和服务发现（`disc:///parley` 须传 `Discoverer`，并由部署方提供服务记录）。应用 key 固定在客户端；传入 context 里的用户 bearer 不会覆盖它。

### 服务地址

运行 `parley serve` 时设置 `PARLEY_GRPC_LISTEN=127.0.0.1:8081` 启用额外的后端端口；不设则保持原来的 HTTP-only 行为。非回环监听**必须**同时配置 `PARLEY_GRPC_TLS_CERT`（证书链 PEM）与 `PARLEY_GRPC_TLS_KEY`（对应私钥 PEM）。本机也可启用 TLS；明文只接受字面量回环 IP，不接受 `:8081`。反代应支持 gRPC/HTTP2 并验证客户端到反代的 TLS。此端口只应对可信业务后端放行。

### 调用边界

| SDK | 注意事项 |
|---|---|
| `CreateMeeting` | 相同租户、请求号、参数可安全重试；参数冲突会拒绝。原生媒体目前最多 2 席。 |
| `HostTicket`、`Invite` | 先验证操作者是本场主持人；不要记录票、邀请或应用 key。邀请是单次兑换的新凭证，响应丢失不宜盲目重试。 |
| `Guests`、`ControlGuest`、`MuteAll` | 可审批、拒绝、个人禁麦/解禁、移出，或设置全场禁麦。`media_pending` 表示后端已受理、媒体侧仍待确认；解禁不等于远程开麦。 |
| `End`、`Usage` | 结束后立即停发媒体票，删房异步。用量按 UTC 日统计观察到的连接，不是账单。 |

`client.Backend` 是完整的生成接口。失败用 `status.Code(err)` 分类；业务错误的 `google.rpc.ErrorInfo` 包含 `domain="parley"` 和 `PARLEY_*` 原因（如 `PARLEY_FULL`）。不要把上游错误或票的内容直接打印到终端用户界面。访客签到、换票仍使用 HTTP；不要把本 SDK 或应用 key 放进客户端。

## 开发和发布检查

- `GOWORK=off go test ./...` 在 `api/`、`sdk/` 分别运行；服务端使用仓库根模块。协议源和生成命令见 [api](../api/README.md)。
- 在仓库根运行 `./test/sdk/run.sh`：临时 Go 文件代理、全新消费者和模块缓存、临时 PostgreSQL、真实 `parley`、`parley-rtc` 和 TLS 监听。消费者的 `go.mod` 不含 `replace`。需要 Go、Docker、Python 3、支持 `-addext` 的 OpenSSL。
- 对外发布分两步：先发布协议模块 `api/vX.Y.Z`；根模块和 SDK 指向已发布的 API，移除本地 `replace`、执行 `go mod tidy` 并用无 workspace 的消费者复验，再发布 `sdk/vX.Y.Z`。根 `vX.Y.Z` 用于服务/SwiftPM，**不会**替代两个 Go 子模块标签。这个仓库的测试不打远端标签，也不上传包。

## 运营后台

当前源码另提供 [admin 子包](admin/README.md)，支持按 Ward 操作员身份查询授权应用、开通应用、查看会话与在线状态、维护参与者绑定。请分开保管运营令牌和业务端密钥。
