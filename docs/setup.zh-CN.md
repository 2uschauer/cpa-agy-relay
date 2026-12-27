# AgyRelay 图文安装指南

[中文首页](../README.zh-CN.md) · [使用参考](reference.zh-CN.md) · [English](setup.md)

使用支持动态库插件的 CPA v8。Linux 的 `no-plugin` 构建无法加载插件。先在运行 CPA 的环境中安装[官方 Antigravity CLI](https://antigravity.google/product/antigravity-cli)。Docker 用户请先检查[容器路径和持久化存储](#docker)。

## 1. 安装插件

打开 CPA 管理面板的 **插件 → 商店**，搜索 **AgyRelay**。核对插件 ID `cpa-agy-relay` 和仓库 `longafterx/cpa-agy-relay`，点击 **安装**。若面板要求确认第三方插件，按提示核对仓库名。也可以[手动安装](#手动安装)。

![商店中的 AgyRelay 安装按钮](images/zh-install.png)

## 2. 确认 agy 路径

打开 **插件 → 已安装**，启用 AgyRelay，点击齿轮。若 CPA 可以通过 `PATH` 找到 `agy`，保留默认值即可。

![已安装列表中的启用开关和设置齿轮](images/zh-edit-plugin.png)

在 Linux 或 macOS 上可运行 `command -v agy` 确认路径。将可执行文件的完整路径填入 `binary_path` 并保存。初次配置可以留空 `workdir`。

![填写 binary_path 并保存](images/zh-agy-path.png)

## 3. 登录 Google

在 Linux 或 macOS 上部署时，使用可信浏览器登录同一站点的 CPA 管理面板，勾选 **记住密码**。账号页会读取该站点保存的管理登录信息。Windows 用户请使用[手动登录](#windows)。

1. 进入侧栏的 **AgyRelay accounts**，点击 **添加账号**。
2. 选择 **打开 Google 登录页**。需要换浏览器时可以复制链接。
3. 将 Google 显示的授权码粘贴回账号页，点击 **添加**。看到已启用的账号后，[发出第一条请求](../README.zh-CN.md#发出第一条请求)。

![使用示例链接的 Google 登录页与授权码输入框](images/zh-google-login.png)

## Docker

运行 `docker exec <容器名> sh -c 'command -v agy'`，确认容器内可执行文件的路径。请为 CPA 的 `auth-dir` 和插件的 `accounts_dir` 分别配置持久化存储，例如 `/data/auth` 和 `/data/agy-accounts`。把账号主目录放到 `auth-dir` 内会让 CPA 扫描到 CLI 的内部文件。[已有账号的迁移说明](reference.zh-CN.md#多账号管理)

## Windows

在 Windows 上用 `agy.exe` 完成 Google 登录，并配置 `binary_path`。在 CPA 的 `auth-dir` 中创建 `agy-relay-work.json`，将下面的邮箱和路径替换为实际值。`home` 指向含有 `.gemini` 的用户主目录，运行 CPA 的用户需要有权访问它。每个账号使用独立的主目录。

```json
{
  "type": "agy-relay",
  "email": "work@example.com",
  "home": "C:/Users/Alice",
  "disabled": false
}
```

## 手动安装

从 [GitHub Releases](https://github.com/longafterx/cpa-agy-relay/releases/latest) 下载与 CPA 所在系统和 CPU 架构一致的 ZIP，核对校验值。将动态库解压到 CPA 的插件目录（默认为 `plugins/`），保留原文件名。Linux 使用 `cpa-agy-relay.so`，macOS 使用 `cpa-agy-relay.dylib`，Windows 使用 `cpa-agy-relay.dll`。

将所需字段合并进 CPA 的 `config.yaml`，按实际情况设置路径。重启 CPA 后检查 **插件 → 已安装**。

```yaml
plugins:
  enabled: true
  configs:
    cpa-agy-relay:
      enabled: true
      binary_path: "/opt/agy/bin/agy"
```

## 从源码构建

准备 Go 1.23 或更高版本、Make 和 C 编译器。以下命令为当前平台构建插件，在 `dist/` 生成 ZIP 安装包和 SHA-256 校验文件。

```sh
git clone https://github.com/longafterx/cpa-agy-relay.git
cd cpa-agy-relay
make package
```

构建指定版本时，先切换到对应标签，再传入去掉 `v` 前缀的版本号。例如，依次执行 `git switch --detach v0.12.0` 和 `make package VERSION=0.12.0`。

[安全说明](../SECURITY.md) · [开发与测试](reference.zh-CN.md#开发与测试)
