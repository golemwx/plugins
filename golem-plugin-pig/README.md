# PiG Agent 插件

`golem-plugin-pig` 将 PiG（Pi in Go）Runtime 嵌入 Golem 插件进程，为私聊和群聊提供隔离的 Agent 会话。消息由 Observer 纳入上下文，最低优先级 Consumer 只处理尚未被前序消费者接管的入站消息。

## 功能

- 订阅所有 `message::*` 消息主题；观察入站、出站事件，但只有入站 Consumer 能触发 Agent 回复。
- 群聊中提及机器人、引用机器人的消息或拍到机器人时必回；其他未点名消息优先使用可选的阿里云百炼 SystemOne 意图判断，未配置或请求失败时按管理员设置的概率兜底。
- 按群/私聊隔离 PiG transcript 与长期记忆；支持管理员切换人格。
- 消息进入模型后可用 `NO_REPLY` 安静跳过，不会在私聊或群聊发送标记文本。
- Agent 能理解当前消息及一层引用消息；按需读取图片、表情、视频封面、语音转写、文本和 DOCX/XLSX/PPTX 附件。
- 文本回复自动引用用户引用的消息；Agent 可转发当前或引用消息中的图片、文件、视频、已有语音和原生表情，也可从 Agent 工作区上传图片、视频和文件。
- Agent 可撤回当前会话中由 PiG 发送的消息；省略消息编号时撤回最近一条，不能撤回他人消息。
- Agent 可创建、查看、取消一次性提醒；提醒持久化到 `state/reminders.json`，私聊提醒发给发起人，群聊提醒回原群 @ 发起人。
- Agent 可收藏原生表情的 MD5 和情绪、含义、场景说明；按说明搜索后直接用 MD5 向当前会话发送原生表情。收藏库不保存源图。
- PiG 内置工具、MCP、Skills、模型配置、Session、人格和记忆保存在插件数据目录中。
- 保留 PiG 固定版本的默认 shell、文件读写等工具行为；插件目录不是操作系统权限沙箱。

## 代码结构

根目录的 Go 代码只有进程入口 `main.go`；其余包直接平铺，不使用 `internal/`：

| 包 | 职责 |
| --- | --- |
| `bot` | 组合 Golem SDK 与 PiG：生命周期、消息路由、工具授权、发送和管理命令，以及对应的适配测试 |
| `policy` | 插件策略配置、群聊策略解析、SystemOne 意图识别和点名/概率判断 |
| `conversation` | Observer 消息日志、会话索引、消息关联与会话键解析 |
| `media` | 当前/引用消息媒体校验、表情 CDN 下载、Office/文本提取和 MIME 判定 |
| `memory` | 会话隔离的长期记忆读写、搜索和重置 |
| `emoji` | SQLite 表情元数据库、旧索引迁移、去重、配额和搜索 |
| `reminders` | 一次性提醒持久化、到期筛选和重试状态 |
| `storage` | 跨平台原子文件替换 |

例如 `emoji` 测试 SQLite 行为，`bot` 测试哪些消息可以收藏、能否仅凭 MD5 调用 Golem 发送；两者不是同一套测试。

## 部署与配置

默认数据根目录为插件可执行文件所在目录下的 `data/pig/`。若插件可执行文件直接部署在 `plugins/` 中，数据目录即 `plugins/data/pig/`。特殊部署可通过 `GOLEM_PLUGIN_DATA_DIR` 指定绝对或相对路径。

PiG 资源使用 `agent/` 作为 Agent Directory，常用文件布局如下：

```text
plugins/data/pig/
├── agent/
│   ├── auth.json       # Provider 凭据
│   ├── models.json     # Provider 和模型定义
│   ├── settings.json   # PiG 设置
│   ├── mcp.json        # MCP Server 配置
│   ├── skills/         # PiG Skills
│   └── sessions/       # PiG Session JSONL
├── personas/           # 人格 Markdown 文件
├── emojis/library.db   # 原生表情标识与语义分析（SQLite）
├── memory/             # 全局只读及会话隔离记忆
├── state/              # Observer 日志、投影索引和一次性提醒
├── .env                # 可选：密钥环境变量
└── .env.example        # 首次启动自动创建的密钥模板
```

首次启动时，插件只在文件不存在时创建 `agent/models.json`、`agent/settings.json` 和 `.env.example`，不会覆盖已有文件。默认模型模板使用 OpenAI 兼容 API，模型为 `gpt-4o-mini`；按实际服务商编辑 `agent/models.json` 中的 `baseUrl`、`api`、模型 ID，并在 `agent/settings.json` 中同步设置 `defaultProvider` 和 `defaultModel`。PiG 的 `auth.json`、`models-store.json` 由 PiG 自行维护；插件不会覆盖它们。

推荐用 `.env` 提供 API Key，不需要配置系统级环境变量：将 `.env.example` 复制为数据目录根目录下的 `.env`，填写密钥。默认模型模板引用 `PIG_MODEL_API_KEY`；启用 SystemOne 意图识别时再填写 `SYSTEMONE_API_KEY`。`.env` 在插件启动时加载，已有进程环境变量优先，不执行 shell 展开或命令。也可在 `agent/auth.json` 使用 PiG 的凭据格式保存字面密钥，但文件会明文保存，应限制数据目录访问权限。修改模型、PiG 设置或 `.env` 后重启插件生效。

`models.json` 的 `cost` 是模型每百万 Token 的价格估算，单位为美元，包含输入、输出及缓存读写价格；PiG 用它计算会话 Token 使用量的估算费用，不影响实际 API 计费、模型请求或回复策略。模板价格为 `0`，避免假设服务商价格；如需估算账单，请按服务商当前定价填写。

群聊概率默认 `0%`。管理员可在群内执行 `/pig policy probability 20` 将当前群未点名消息的概率设为 `20%`；在私聊中执行则修改全局默认概率。也可用 `/pig policy show` 查看当前策略。MCP Server 与 Skills 由管理员维护；MCP 可能执行本机进程或访问网络，应只配置可信来源。

群聊策略和运行限制由 Golem 插件配置管理。默认群聊回复概率为 `0%`，SystemOne 意图识别默认启用但未配置时自动跳过；私聊自动回复默认启用。SystemOne API Key 通过环境变量提供，默认变量名为 `SYSTEMONE_API_KEY`，实际请求会把未点名群消息正文发送给阿里云百炼。

## 管理命令

以下命令只允许宿主管理员执行：

| 命令 | 说明 |
| --- | --- |
| `/pig status` | 查看 PiG Runtime、默认模型、SystemOne 和默认群聊概率 |
| `/pig policy show [group-id]` | 查看当前群或指定群策略；私聊中省略群标识时查看全局默认 |
| `/pig policy probability <0-100> [group-id]` | 设置当前群、指定群或全局默认概率 |
| `/pig policy intent <on\|off> [group-id]` | 开启或关闭当前群、指定群或全局意图判断 |
| `/pig policy emoji [owner_private\|private\|all\|off]` | 不带参数查看全局表情收藏范围，带参数修改；不改变回复概率 |
| `/pig mention [name...]` | 查看或设置点名名称；使用 `/pig mention clear` 清空并回退到机器人昵称 |
| `/pig persona list` | 列出可用人格文件 |
| `/pig persona use <persona-id> [group-id]` | 为当前群、指定群或全局默认切换人格 |
| `/pig memory reset [group-id\|all] [confirm]` | 清理当前会话或指定群 transcript 与记忆；全量清理需 `all confirm` |

人格文件放在 `personas/<persona-id>.md`，ID 只允许字母、数字、短横线和下划线。默认人格偏日常聊天风格：简短、口语化、不套客服或 coding agent 式汇报，同时保持事实和身份诚实。回复最多拆成两条消息，自动去除空行；切换后从下一条新消息生效。长期记忆工具只允许 Agent 读写当前会话对应的记忆文件；`memory/global.md` 仅供读取。

## 表情收藏策略

默认 `owner_private` **只允许从宿主绑定的管理员私聊中收藏**，不认昵称、群主或群管理员；查不到绑定时不收藏。`private` 开放所有私聊，`all` 再开放群聊，`off` 停止新增。例：`/pig policy emoji private`；也可以在 `plugins/config.toml` 的 `[pig.config]` 下设置 `emoji_collection = "private"`。这只决定表情从哪里入库：各会话仍可看当前消息、原样转发表情，以及搜索并发送已收藏表情。库是共享的，分析写表情本身，不写聊天隐私。

Observer 不下载或收藏表情。旧版允许从任意会话收藏，但仍需消息先被 Consumer 选中、再由模型调用工具；新版在此基础上校验来源和本轮是否读过图。即使选 `all` 也不扫描群历史或逐张后台分析；按表情 MD5 去重，**全库每个本地自然日最多新增 20 个，总数最多 500 个**。重复项保留原分析，不占新增名额；达到上限不影响聊天和发送。

新版首次加载时从旧 `emojis/<sha256>.json` 导入有效的表情 MD5 和分析，无需 `.bin`；缺少可发送 MD5 的条目跳过，迁移不占当天新增名额。不自动删除旧文件。确认新版可搜索、发送后，可备份并移走旧 `.json`、`.bin`，保留 `library.db`。这是收藏库的存储约定；用于读图的工具结果还可能存在于 PiG 的会话历史中。

## 长期记忆何时写入

`memory/private/` 和 `memory/groups/` 是长期笔记，不是聊天日志。启动时只建目录；只有 `append_memory` 成功才创建当前会话的 `<会话哈希>.md`。普通聊天记在 Observer 日志和 PiG Session，不会逐条复制到记忆。模型收到明确的长期偏好或约定时应使用工具，不能只口头说“记住了”。可在私聊说“请记住：我喝茶不加糖”，再查看 `memory/private/` 和 `agent/sessions/` 中的 `append_memory` 工具结果；在群里测试要先让该消息进入 Agent，例如 @ 机器人。

## 回复与媒体限制

- 点名检测优先使用结构化提及，再匹配管理员配置名称或机器人昵称。未点名群聊优先调用 SystemOne；负向结果直接跳过，调用失败则回退到配置概率。
- Agent 只会按需读取当前消息及一层直接引用的附件；编号仅在本轮有效。媒体下载和工作区上传上限默认 `10 MiB`，最大可配置 `50 MiB`，文本提取结果最多 `256 KiB`。
- 到期提醒按创建会话投递：私聊发给当前发起人，群聊回到原群并 @ 创建者；不会把群聊提醒转成私聊或发到其他群。旧版缺少会话标识的提醒会标记失败，不会冒险私聊。提醒在插件重启后恢复，发送失败最多重试 5 次。提醒文件保存消息正文、群标识和发起人标识，请按聊天记录同等保护。
- 图片按 `cdnmidimgurl` 与 `aeskey` 经 Golem CDN 能力下载；表情包优先直接请求消息 XML 中的 `cdnurl`，缺少 URL 时仅在同时提供 CDN ID 和 AES key 时回退到 Golem CDN。引用表情可能只有表情 MD5，此时可以按 MD5 转发，但没有图片预览，插件不会推测其内容。解析引用表情时会去除载荷尾标记并还原协议分隔符；XML 解码会将 `&amp;` 还原为查询参数分隔符 `&`。URL 请求限制为 HTTP(S) 默认端口、公网目标及有限重定向，响应仍受 `max_media_bytes` 上限约束。
- Observer 的图片/表情记录只保存摘要，不保存 CDN 下载凭据。引用回复自动使用原消息 ID；不会把 CDN ID 或 AES Key 暴露给模型。
- `forward_incoming_media` 可转发当前或引用消息中的图片、文件、视频、已有语音和表情；表情只需有效表情 MD5，不需下载、收藏或上传图片。
- `send_workspace_media` 只读取 Agent 工作区内的相对路径，支持图片、视频和文件，并固定发送至当前会话。工作区外路径会被拒绝。
- 图片 MIME 类型优先根据下载内容探测，避免消息格式字段为空时把 JPEG/GIF 错标为 PNG。
- 支持图片和表情理解、视频封面查看、UTF-8 文本、DOCX/XLSX/PPTX 提取，以及图片/文件/视频/已有语音转发。视频只提供封面，PDF 提取和音视频转录尚未实现。
- 语音已有识别文本时可供 Agent 使用；当前 Golem SDK 没有语音下载/上传 API，因此不能读取原始语音或发送新生成的语音，只能转发已有语音消息。
- 撤回工具仅验证当前会话内 PiG 自己发送过的消息 ID；平台撤回时限及服务端策略仍由 Golem/Core 决定。
- SystemOne 请求有超时和响应大小限制；插件队列有界，队列满时不会阻塞 Golem 消费者回调。
- 定时提醒由插件内的一秒轮询调度器执行，不依赖 Agent Session 在到期时仍保持打开。插件未运行期间到期的提醒会在下次启用后补发。
- 首期没有 Web 管理页面；通过 `/pig` 命令配置策略和人格。

## 构建与测试

在插件模块目录执行：

```powershell
$goFiles = rg --files -g '*.go'
gofmt -w $goFiles
go test ./...
go vet ./...
```

依赖版本在 `go.mod` 中固定。PiG 是 0.x 项目，升级前应重新验证 Session 恢复、系统提示更新、自定义工具和关闭行为。
