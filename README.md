# Golem 插件开发

本仓库收录 Golem Frame 的 Go 插件示例。每个 `golem-plugin-<id>` 都是独立 Go 模块，通过 `github.com/golemwx/sdk` 与 Frame 通信；插件以独立进程运行，由 Frame 加载和管理。

## 两种创建方式

需要 Go 1.27.3 或更新版本。插件模块需要能下载 `github.com/golemwx/sdk` 及其依赖。

### 方式一：使用 Golem CLI 快速初始化

```sh
go install github.com/golemwx/plugin-template/cmd/golem@latest
```

确保 Go 安装目录在 `PATH` 中：如果设置了 `GOBIN`，将其加入 `PATH`；否则将 `$(go env GOPATH)/bin`（Windows 默认通常是 `%USERPROFILE%\go\bin`）加入 `PATH`。重新打开终端后即可使用 `golem`。

#### 创建并构建插件

在本仓库根目录运行：

```sh
golem plugin init daily-news
golem plugin build daily-news
```

初始化会生成 `golem-plugin-daily-news/`，其中包含独立的 `go.mod`、入口 `main.go` 和插件 README。若当前目录处于启用状态的 Go 工作区，CLI 会把新模块加入 `go.work`；否则会在新模块中执行 `go mod tidy`。

构建默认使用当前操作系统和架构，产物写入当前目录下的 `plugins/`：Windows 为 `plugins/golem-plugin-daily-news.exe`，Linux/macOS 为 `plugins/golem-plugin-daily-news`。交叉编译示例：

```sh
golem plugin build daily-news -os=linux -arch=amd64
```

模板插件订阅普通文本消息。将构建出的二进制放入 Frame 运行目录的 `plugins/` 后，Frame 启动时会扫描插件；Frame 已运行时，可由管理员发送 `/pm load daily-news` 加载。启用后发送普通文本 `daily-news ping`（不带斜杠），插件会回复 `daily-news pong`。

### 方式二：手动创建 Go 项目并添加 SDK

如果需要自定义项目或不使用 CLI，可在本仓库根目录创建独立 Go 模块。目录名使用 `golem-plugin-<id>`，并在 `go.mod` 中引入 SDK：

```sh
mkdir golem-plugin-greeter
cd golem-plugin-greeter
go mod init example.com/golem-plugin-greeter
go get github.com/golemwx/sdk@latest
```

自行创建 `main.go`，实现 SDK 的 `plugin.Plugin` 接口并在入口调用 `plugin.Serve`；最小可运行示例见[插件开发指南](插件开发指南.md#最小可运行插件)。整理依赖并验证：

```sh
go mod tidy
go test ./...
```

手动构建不需要安装 Golem CLI。在仓库根目录执行下面的命令，将 `<id>` 替换为插件 ID：

```sh
mkdir -p plugins
go -C golem-plugin-greeter build -o ../plugins/golem-plugin-greeter .
```

PowerShell 下可用 `New-Item -ItemType Directory -Force plugins` 创建输出目录，再将构建输出指定为 `../plugins/golem-plugin-greeter.exe`。手动创建的模块若要加入活动工作区，在工作区根目录执行 `go work use ./golem-plugin-greeter`。完整创建流程、SDK 能力清单和使用说明见[插件开发指南](插件开发指南.md)。

## 开发插件

插件创建方式和完整开发流程见[插件开发指南](插件开发指南.md)。下文列出核心接口要点。

### 插件入口与生命周期

从 CLI 生成或手动创建的 `main.go` 开始开发：

- 在 `Metadata()` 中设置稳定的插件 ID、展示名称、描述、作者、版本和消费者优先级。ID 应与模块目录和最终二进制文件名中的 `<id>` 一致。
- 在 `Subscriptions()` 中声明需要接收的主题，以及观察者（Observer）或消费者（Consumer）模式。
- 在 `OnObserve()` 或 `OnConsume()` 中处理事件。观察者接收事件但不改变消费者路由；消费者返回 `true` 表示已处理，返回 `false` 则允许后续消费者继续处理。
- 使用 `plugin.Serve(&yourPlugin{})` 启动插件进程。Frame 会按 SDK 契约连接插件并注入其声明的宿主能力。

订阅、回调和元数据应保持一致：只实现消费者回调并不会自动订阅主题，插件也不应把出站消息误当成入站消息处理。可参照 [hello 插件](golem-plugin-hello/main.go) 的文本消息消费与能力实现，以及 [example 插件](golem-plugin-example/main.go) 的观察者、消费者、命令、会话租约和跨插件能力调用。

### 按需添加功能

插件可根据需要声明命令、跨插件能力和业务配置，并使用 SDK 注入的服务完成宿主交互。实现细节以当前 SDK API 和示例代码为准：

- 命令：声明命令树和处理器，通过 Frame 的命令入口调用。
- 跨插件能力：提供方声明能力名称和请求/响应格式；调用方通过 SDK 能力接口请求，不依赖提供方进程或数据库路径。
- 配置：使用 SDK/Frame 配置能力保存和更新配置，不要把运行配置或密钥写入源码。
- 消息及其他业务服务：使用 SDK 注入的能力，不要绕过 Frame 直接依赖其内部实现。

建议为输入校验、错误路径和消息路由补充单元测试。插件模块内运行：

```sh
cd golem-plugin-daily-news
go test ./...
```

回到本仓库根目录后，使用 CLI 构建当前插件：

```sh
golem plugin build daily-news
```

插件 ID 长度为 1–64，只能包含英文字母、数字、连字符和下划线。`all`、Windows 设备名以及 `v1` 等保留名称不可使用。初始化不会覆盖已存在的 `golem-plugin-<id>` 目录。

## 示例插件

| 插件 | 示例内容 |
| --- | --- |
| [hello](golem-plugin-hello/) | 文本消息消费者与 `hello` 跨插件能力 |
| [example](golem-plugin-example/) | 观察者、消费者、命令、会话租约和能力调用 |
| [cron](golem-plugin-cron/) | 定时计划命令、配置管理和能力调用，详见 [插件说明](golem-plugin-cron/README.md) |
| [statistics](golem-plugin-statistics/) | 消息观察、SQLite 存储、统计命令和历史查询能力，详见 [插件说明](golem-plugin-statistics/README.md) |
| [render](golem-plugin-render/) | 文本、Markdown 和 HTML 图片渲染能力，详见 [插件说明](golem-plugin-render/README.md) |
| [music](golem-plugin-music/) | 音乐命令及卡片消息，详见 [插件说明](golem-plugin-music/README.md) |
| [pig](golem-plugin-pig/) | 多包结构的机器人插件示例，涵盖消息、命令、存储和媒体处理 |
| [reread](golem-plugin-reread/) | 阅读相关消息处理插件 |
| [test](golem-plugin-test/) | 插件开发与联调测试模块 |

所有插件均有自己的 `go.mod`。在本仓库根目录可用 `task build:all` 构建所有插件，或用 `task build:<id>` 构建单个插件；也可进入任一插件目录单独执行 `go test ./...`。

## 部署提示

- Frame 从其运行目录下的 `plugins/` 扫描插件，文件必须直接放在该目录，不能再嵌套子目录。
- 文件名必须为 `golem-plugin-<id>`；Windows 使用 `.exe` 后缀。Linux/macOS 二进制需要有执行权限。
- 新插件可在 Frame 启动时加载；运行中部署时使用 `/pm load <id>`。升级前可先 `/pm unload <id>`，替换二进制后再加载。
- 插件业务配置集中由 Frame 管理，配置格式和必填字段请查阅对应插件 README。

更多 Frame 配置、插件启停和运行目录说明见 [Golem Frame README](https://github.com/golemwx/frame#readme)。
