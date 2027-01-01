# Parley 运营接口

可信控制台后端导入 `github.com/luminyra/parley/sdk/go/admin`。每次请求传入当前操作员的 Ward 访问令牌，服务端校验受众、`parley_admin` 角色和应用授权。使用 HTTPS 源地址，本地测试可使用回环 HTTP。

```go
c, err := admin.New(origin)
if err != nil { return err }
op, err := c.Operator(ctx, token)
if err != nil { return err }
for _, app := range op.Apps {
    page, err := c.Sessions(ctx, token, app, admin.SessionFilter{})
    if err != nil { return err }
    // 处理 page.Sessions，使用 page.Next 继续翻页。
    _ = page
}
```

- 用 `Enrollment` 查询开通状态。调用 `Enroll` 还需要 `parley_enroll`，首次返回的后端密钥请直接存入密钥管理系统，禁止记录完整响应。
- 用 `Settings` 读取应用的房间上限。调用 `UpdateSettings` 还需要 `parley_settings`，传入读到的 `Revision`；期间有人改过则返回 409，应重新读取后再改。需要支持该接口的 Parley 版本。
- 用 `Overview` 查询总览，`Sessions` 和 `UserSessions` 检索会话，`People` 按偏移量查参与者，`Presence` 查看在线快照。查询始终指定一个已授权的应用。
- `LinkUser` 和 `UnlinkUser` 需要 `parley_link_users`。写入前核对会话、参与者身份和业务用户 ID。超时后先回查状态。
- 建议为调用设置截止时间。`NewWithClient` 复制传入的客户端并禁用 Cookie 和重定向。SDK 不自动重试写操作。用 `errors.As` 提取 `*admin.Error`。
