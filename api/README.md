# Parley 后端协议

`proto/parley/v1/backend.proto` 是面向可信业务后端的 gRPC 合约。保持字段号和已有 RPC 兼容；生成代码与协议一起提交。不含客户端信令或媒体帧。

在 `api/` 下，使用 protoc 34.2、protoc-gen-go v1.36.12、protoc-gen-go-grpc v1.5.1：

```sh
protoc -I proto --go_out=gen/go --go_opt=paths=source_relative \
  --go-grpc_out=gen/go --go-grpc_opt=paths=source_relative proto/parley/v1/backend.proto
GOWORK=off go test ./...
```

Go 包：`github.com/luminyra/parley/api/gen/go/parley/v1`。常规接入优先用[后端 SDK](../sdk/go/README.md)。
