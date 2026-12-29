# <img src="internal/plugin/assets/agy-relay.svg" width="34" alt=""> AgyRelay

[English](README.md) · **简体中文** · [下载](https://github.com/longafterx/cpa-agy-relay/releases/latest) · [图文安装](docs/setup.zh-CN.md) · [使用参考](docs/reference.zh-CN.md)

**在 Codex 等客户端里使用 Google Antigravity 模型。** AgyRelay 是 CLIProxyAPI（CPA）插件。沿用现有的 CPA 地址和 API 密钥，选择 `agy-relay/default` 即可开始对话。

官方 `agy` CLI 负责 Google 登录，客户端负责授权和执行工具。你可以添加多个账号，分别查看额度。

## 快速开始

账号页需要支持动态库插件的 **CPA v8.1.29 或更高版本**。Docker 用户请先在 CPA 服务的 `volumes` 下追加 `- ./agy-relay:/agy-relay`，保留原有挂载并重建容器。[已有账号请先备份](docs/setup.zh-CN.md#docker)。

同一个插件包支持原生 ABI v1 和 v2。CPA 加载时自动选择，当前协议显示在账号页的 CLI 信息旁。[兼容性与回退](docs/reference.zh-CN.md#插件协议与回退)

1. **安装插件**　打开 CPA 的 **插件 → 商店**，搜索并安装 **AgyRelay**（`cpa-agy-relay`）。
2. **安装 CLI**　在 **插件 → 已安装** 中启用插件。勾选「记住密码」登录同站点的 CPA 面板，打开 **AgyRelay accounts → 安装 agy**。插件会下载并校验 [Google 官方 CLI](https://antigravity.google/product/antigravity-cli)。已有安装会优先使用，也可以在齿轮设置中指定 `binary_path`。
3. **登录 Google**　打开 **AgyRelay accounts → 添加账号**，完成 Google 登录并粘贴授权码。

面板添加账号支持 Linux 和 macOS。[Windows 手动登录](docs/setup.zh-CN.md#windows) · [Docker 路径和存储](docs/setup.zh-CN.md#docker)

如需通过 CPA 的代理访问 Google，请在安装 CLI 或添加账号前设置 CPA 的代理 URL，并到 **AgyRelay accounts** 打开 **使用 CPA 代理**。该开关默认关闭，作用于 CLI 检查和下载，以及所有账号的服务端请求。Google 登录网页仍使用浏览器的网络。[代理设置和适用范围](docs/reference.zh-CN.md#使用-cpa-代理)

## 发出第一条请求

账号启用后，新建对话并选择 `agy-relay/default`。也可以把密钥存入环境变量 `CPA_API_KEY`，在本机验证。

```bash
curl -sS http://127.0.0.1:8317/v1/responses \
  -H "Authorization: Bearer $CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "agy-relay/default",
    "input": "Reply with just OK."
  }'
```

在响应的 `output` 中看到 `OK` 即表示接入成功。访问 `/v1/models` 查看账号可用的模型。

## 继续使用

- **接入客户端**　[流式响应](docs/reference.zh-CN.md#发送请求) · [图片和附件](docs/reference.zh-CN.md#图片和其他附件) · [工具调用](docs/reference.zh-CN.md#客户端工具调用) · [继续会话](docs/reference.zh-CN.md#继续会话)
- **管理账号**　[多账号路由](docs/reference.zh-CN.md#多账号管理) · [用量与额度](docs/reference.zh-CN.md#用量与额度)
- **部署与调优**　[配置项](docs/reference.zh-CN.md#配置项) · [进程复用与回收（v0.12.0+）](docs/reference.zh-CN.md#推理进程的生命周期) · [安全说明](SECURITY.md)

---

独立维护，源自 [CLIProxy Antigravity](https://github.com/adeebahmad01/cliproxy-antigravity) · [贡献指南](CONTRIBUTING.md) · [MIT 许可证](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.md)
