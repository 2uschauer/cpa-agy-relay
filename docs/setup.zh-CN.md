# AgyRelay 图文安装指南

[中文首页](../README.zh-CN.md) · [使用参考](reference.zh-CN.md) · [English](setup.md)

请使用支持动态库插件的 CPA v8.1.29 或更高版本。CPA v8.1.28 缺少账号页所需的插件运行代次。Linux 的 `no-plugin` 构建无法加载插件。Docker 用户请先配置[容器挂载](#docker)。Linux（glibc）和 macOS 的 AMD64、ARM64 环境可在账号页安装[官方 Antigravity CLI](https://antigravity.google/product/antigravity-cli)。

## 1. 安装插件

打开 CPA 管理面板的 **插件 → 商店**，搜索 **AgyRelay**。核对插件 ID `cpa-agy-relay` 和仓库 `longafterx/cpa-agy-relay`，点击 **安装**。若面板要求确认第三方插件，按提示核对仓库名。也可以[手动安装](#手动安装)。

![商店中的 AgyRelay 安装按钮](images/zh-install.png)

## 2. 安装或复用 agy

打开 **插件 → 已安装**，启用 AgyRelay。将 `binary_path` 保持为默认值 `agy`。

![已安装列表中的启用开关和设置齿轮](images/zh-edit-plugin.png)

在同一站点勾选「记住密码」登录管理面板。打开 **AgyRelay accounts**，核对平台和挂载状态。如需代理，先设置 CPA 网络代理并打开 **使用 CPA 代理**。点击 **安装 agy**，等页面显示版本号。插件会校验官方安装包，安装过程中可以离开页面。

![容器已挂载，可以点击安装 agy](images/zh-cli-install.png)

如果已在 CPA 所在环境手动安装 CLI，插件会优先使用找到的程序。也可以打开齿轮，将 `binary_path` 设为容器内的完整路径。插件不会覆盖外部安装。

![填写 binary_path 并保存](images/zh-agy-path.png)

## 3. 登录 Google

在 Linux 或 macOS 上部署时，使用可信浏览器登录同一站点的 CPA 管理面板，勾选 **记住密码**。账号页会读取该站点保存的管理登录信息。Windows 用户请使用[手动登录](#windows)。

1. 进入侧栏的 **AgyRelay accounts**，点击 **添加账号**。
2. 选择 **打开 Google 登录页**。需要换浏览器时可以复制链接。
3. 将 Google 显示的授权码粘贴回账号页，点击 **添加**。看到已启用的账号后，[发出第一条请求](../README.zh-CN.md#发出第一条请求)。

![使用示例链接的 Google 登录页与授权码输入框](images/zh-google-login.png)

## Docker

使用支持插件的 CPA 镜像。保留已有的配置、`auths`、插件和日志挂载，在 CPA 服务的 `volumes` 下**追加一行**。

```yaml
- ./agy-relay:/agy-relay
```

宿主机上的 `./agy-relay` 要允许 CPA 进程读写、执行和创建硬链接。只允许可信用户访问，避免放入代码仓库或公开备份。已有容器请先看下方迁移说明。新部署运行 `docker compose up -d`，打开账号页确认显示「已挂载 /agy-relay」，然后[安装 CLI](#2-安装或复用-agy)。

![未挂载时的 Compose 配置提示](images/zh-cli-mount.png)

- `/agy-relay/bin/agy` 是当前程序，`versions/` 保留历史版本，`runtime.json` 记录托管状态。检查版本可直接执行 `docker compose exec cli-proxy-api /agy-relay/bin/agy --version`，服务名按实际替换。
- `accounts/<账号>/.gemini/` 存放该账号的 CLI 登录和会话数据，`config/conversation.key` 用于签名，`cache/` 存放模型缓存。**CPA 的 `auth-dir` 仍需单独持久化**，其中的注册文件记录账号状态和 HOME。禁止把运行数据放进 `auth-dir`。
- 面板根据容器内可见的挂载表进行判断。临时卷、只读卷和 `noexec` 卷会有提示。重建时仍需复用同一个宿主机目录或命名卷。插件不会更改宿主机 Docker 配置。
- 停写后一起备份整个运行目录、CPA 的 `auth-dir` 和外部账号目录。使用保留硬链接、隐藏文件和权限的工具（如 tar），恢复时保持相同的容器内路径。若把 `bin/agy` 和对应版本恢复成两个独立文件，面板会按手动安装处理，避免覆盖。

**从旧容器升级**　删除旧容器前，先停写并备份 CPA 的 `auth-dir`、所有账号的原 HOME 和已有签名密钥（通常为 `/root/.config/cpa-agy-relay/conversation.key`）。保留原路径的挂载最容易继续使用旧会话。原密钥仍可见时，首次需要签名会自动复制它并保留原件。若旧容器要先被删除，提前把密钥放到新卷的 `config/conversation.key`，权限设为 `0600`，不要覆盖已有密钥。新挂载不会自动搬迁账号。[手动迁移账号](reference.zh-CN.md#多账号管理) · [管理 CLI 版本](reference.zh-CN.md#管理-cli-版本)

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
      binary_path: "agy"
```

## 从源码构建

准备 Go 1.26.10 或更高版本、Make 和 C 编译器。以下命令为当前平台构建插件，在 `dist/` 生成 ZIP 安装包和 SHA-256 校验文件。

```sh
git clone https://github.com/longafterx/cpa-agy-relay.git
cd cpa-agy-relay
make package
```

默认的 `make package` 生成同时支持 v1 和 v2 的动态库。如需提前准备回退包，在同一份源码上运行 `make package ABI=v1`。纯 v1 包和校验文件写入 `dist/v1/`，文件名以 `_v1.zip` 结尾。两个包内的动态库同名，备用包请保存在插件目录之外。详见[插件协议与回退](reference.zh-CN.md#插件协议与回退)。

构建指定版本时，先切换到对应标签，再传入去掉 `v` 前缀的版本号。例如，依次执行 `git switch --detach v0.12.0` 和 `make package VERSION=0.12.0`。

[安全说明](../SECURITY.md) · [开发与测试](reference.zh-CN.md#开发与测试)
