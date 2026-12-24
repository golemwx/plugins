# PiG Agent 插件设计方案

> 状态：已按审阅后的方案完成首期实现；当前限制见第 8 节和第 13 节。  
> 目标模块：`golem-plugin-pig`  
> 设计日期：2026-11-28

## 1. 概要

将当前模板插件改造为基于 PiG（Pi in Go）的 Golem Agent 插件。插件通过 Golem SDK 的 Observer 将全部入站和出站消息纳入对应会话上下文，再由低优先级 Consumer 对尚未被其他消费者接管的入站消息按会话策略决定是否回复；PiG 为每个会话维护独立上下文，并可调用 MCP、Skills、记忆工具和按需 CDN 媒体工具。宿主管理员通过 `/pig` 配置回复策略与人格。

核心设计原则：

1. **分离消息观察与回复**：Observer 记录所有入站/出站消息；低优先级 Consumer 只对尚未被前序消费者接管的入站消息触发回复。
2. **每个会话隔离 Agent 状态**：群聊会话、私聊会话各自拥有独立上下文和记忆范围，不混用聊天历史。
3. **按需处理媒体**：消息先以文本/媒体元数据进入上下文；模型只有在需要时才调用受限工具下载、解析或发送媒体。
4. **策略显式且可配置**：群聊点名必回；未点名时优先使用已配置的 SystemOne 判断，否则按概率回复；SystemOne 不可用时回退到概率策略。
5. **资源限定在插件数据根目录**：PiG 配置、MCP、Skills、人格、会话记录和记忆统一位于 `plugins/data/pig/` 下。
6. **Agent 与 Golem 插件同进程运行**：PiG 作为 Go SDK 依赖嵌入 `golem-plugin-pig`，不额外部署 Agent Runtime 服务或另写一个桥接插件；Golem 能力适配仅存在于本插件内部。

## 2. 目标与范围

### 2.1 本期目标

- 以 Observer 模式订阅 `topic.MessageAll` 双向消息，将所有入站、出站消息（包括系统提示和其他插件发出的消息）纳入相应会话上下文；事件去重由 Core 负责。
- 以最低优先级 Consumer 订阅 `topic.MessageAll` 入站消息，只对尚未被其他消费者接管的消息启动回复流程；出站观察不依赖 Consumer 链是否继续。
- 注入 Golem 消息与 CDN 能力；Agent 可按需读取当前消息及一层引用消息的媒体，转发图片、文件、视频、语音和表情，并从自身工作区上传图片、文件和视频。引用回复自动关联原消息；撤回只允许操作当前会话内由 PiG 发送的消息。
- 用户要求稍后通知时，Agent 可创建面向当前发起人的一次性提醒；私聊提醒发给发起人，群聊提醒回到原群并 @ 发起人。
- 按来源策略收藏原生表情 MD5 与表情的情绪、含义、适用场景，按分析文本检索并发送原生 Emoji 消息；表情库不保存图片。
- Agent 最终回复恰为 `NO_REPLY` 时不发送任何消息，私聊和群聊均适用。
- 群聊点名消息必回复；未点名时优先调用已配置的 SystemOne 判断，未配置或调用不可用时按概率回复；策略支持全局默认和单群覆盖。
- 管理员可通过 `/pig` 查看和修改策略、查看及切换人格。
- 使用 PiG Go SDK 在当前 Golem 插件进程内嵌入 Agent Runtime；MCP 和 Skills 按 PiG 约定发现，资源目录显式指向插件数据根目录。
- Agent、Golem 事件处理和能力调用由同一个 `golem-plugin-pig` 插件实例管理；不启动独立 Agent 服务，不新增第二个 Golem 插件作为适配器。
- 在 `plugins/data/pig/` 中保存 PiG 运行所需文件、人格定义、会话记录和插件记忆。
- 预留未来 statistics 插件聊天记录读取接入点；该插件/能力尚未实现，不作为首期运行依赖。

### 2.2 非目标（首期）

- 不改造 Golem Frame、SDK、消息协议或 CDN 服务。
- 不新增 Golem 媒体协议；当前公开 SDK 没有语音下载和上传能力，原始语音只能转发已有消息，不能读取音频内容或发送新生成语音。
- 不在本插件中实现通用 MCP Server 管理界面；管理员通过受控文件配置 MCP。
- 不承诺识别任意二进制格式；当前支持图片、UTF-8 文本和常见 Office 文档，不支持 PDF 文本提取或音视频转录。视频理解仅提供封面，不代表完整视频内容。
- 不改造 PiG 内置 shell、文件读写等默认工具，沿用所固定 PiG 版本的默认行为；插件数据根目录用于 Agent 配置和会话资源，不构成操作系统权限沙箱。
- 不将 SystemOne API 凭据写入日志、会话提示词或普通群聊消息。

## 3. 现有技术边界与设计约定

- 当前插件模块基于 `github.com/golemwx/sdk`，SDK 支持 `Observer`、`Consumer`、方向限定订阅、`topic.MessageAll` 层级主题匹配、`message.Ability`、`cdn.Ability`、命令 `ScopeOwner` 和 `plugin.Config[T]`。
- SDK 的 CDN 能力包含图片、视频、视频封面和文件下载，以及图片、视频和文件上传；没有公开的语音下载/上传方法。表情消息若包含 `cdnurl`，插件受限请求该 URL，不将它误作 CDN 文件 ID。
- `Message.Quote` 复用 `Message` 保存被引用原消息资料：`Sender.Username` 为 `fromusr`，`Member.Username` 为群聊 `chatusr`，`Content`、`Type`、`ID`、`Timestamp` 为原消息元数据；文本回复完整保留引用元数据，图片、视频和表情引用保持原有行为。服务端消息 ID 使用 `uint64`。PiG 可通过自定义工具转发当前或引用消息附件，并从 Agent 工作区发送图片、视频和文件。
- PiG 官方 Go SDK 明确支持在 Go 程序中创建并控制 PiG Session，而不启动 CLI 子进程；公开包提供 Runtime、Session 和自定义 Agent Tool 等扩展点。插件可在同一进程内将 Golem 的 `message.Ability`、`cdn.Ability` 包装为 Agent 工具。
- PiG 支持通过 Agent Directory 加载 MCP 配置和 Skills；PiG Session 可以持久化为 JSONL。PiG 当前仍为 0.x，官方说明 API 尚未稳定且 Windows 支持为 preview，集成必须固定版本并验证目标平台，不使用 `latest` 浮动依赖。
- PiG 的主要产品形态是终端 Agent；Go SDK 可在当前进程内创建和控制 Session，但不提供本项目所需的 Web Dashboard。首期只通过 `/pig` 命令管理，浏览器管理面板留待后续。
- PiG 仍处于 0.x，SDK API 尚未稳定；动态更新 persona、导入外部消息到活动 Session、多个并发 Session、取消及关闭顺序需在固定版本原型中验证。
- SystemOne 在本文中指阿里云百炼 Decision Model API；官方契约已核对并列于第 6.4 节和参考资料。官方文档未给出适用于所有 workspace/地区/账号的统一限流数值，实施时须遵循账号配额并对 `429`、超时和限流做有界处理。

## 4. 总体架构

```mermaid
flowchart LR
    Frame[Golem Frame] -->|message::* Observer，双向| Observer[上下文观察器]
    Observer -->|入站/出站事件| Ingest[有序会话上下文写入]
    Frame -->|message::* Consumer，仅入站，最低优先级| Plugin[golem-plugin-pig 进程]
    Plugin -->|策略判断、关联已观察事件、入队| Queue[有界会话队列]
    Queue --> Worker[Agent Worker]
    Worker --> Policy[群策略与人格解析]
    Policy -->|可选| SystemOne[SystemOne 意图 API]
    Worker -->|同进程 Go SDK 调用| Session[内嵌 PiG Runtime / Session]
    Session --> Model[配置的模型 Provider]
    Session --> MCP[MCP Servers]
    Session --> Skills[Skills]
    Session --> Memory[插件记忆工具]
    Session -->|按需工具调用| Media[当前消息媒体工具]
    Media -->|DownloadImage / DownloadFile| CDN[Golem CDN Ability]
    Worker -->|Messages.Send| Frame
    History[未来 statistics 聊天记录能力] -. 可选读取适配 .-> Memory
    Admin[宿主管理员 /pig 命令] --> Config[SDK 持久化配置]
    Admin --> Persona[人格文件]
```

`golem-plugin-pig` 是唯一需要部署的 Golem 插件。PiG Runtime 以 Go 依赖链接进该插件二进制，并在插件进程内运行；不启动另一个 Agent Runtime 进程，也不需要另一个 Golem 适配器插件。PiG 的工具接口与 Golem 能力之间需要少量本地封装代码，但这是插件内部组成，不是独立部署单元。

插件进程内共享 PiG 的模型/资源服务，但按会话创建并持有独立 Session。首期不启动 Web 管理服务，只通过 `/pig` 命令管理；未来若增加管理面板，仍作为同一插件进程内的可选功能，不拆成外部 Agent Runtime 或桥接插件。

PiG 官方 Go SDK 暴露 Runtime/Session 创建与控制能力，但没有承诺内置“子代理”API，也未承诺多个 Session 可安全并发运行。后续可由插件注册 `delegate_task` 工具，在受限 Worker 中尝试创建独立 PiG Session 执行耗时任务；主 Session 不等待它完成，先发送当前答复，子任务完成后再通过消息能力发送结果。此能力属于插件编排，不宣称是 PiG 原生子代理；并发限额、超时、取消、会话资源回收、回复目标及重复发送控制须在固定 PiG 版本原型中验证，首期不作为阻塞消息回复的能力。

## 5. 插件入口与消息投递

### 5.1 能力注入

插件实例显式声明并接收：

- `message.Ability`：使用 `Send` 向来源私聊或群会话发送 Agent 回复。
- `cdn.Ability`：Agent 工具按需下载或上传图片、文件、视频等媒体；表情消息中的 `cdnurl` 由插件受限 HTTP 客户端直接请求。消息能力负责发送媒体消息。
- `contact.Ability`：通过 `List` 找到 `TypeSelf` 联系人，用于未配置点名名称时回退到机器人昵称；不能把 `GetOwner` 返回的宿主管理员资料误作机器人昵称。
- PiG Runtime、会话注册表、策略配置、队列和生命周期 context：由插件自身构造并管理，不通过 Golem 能力猜测或全局变量共享。

### 5.2 订阅策略

声明两个 `topic.MessageAll` 订阅，SDK 的主题匹配会覆盖所有 `message::*` 子主题，无须逐一维护图片、文件、语音等主题：

- **Observer + `DirectionMutual`**：记录所有入站和出站消息到会话上下文，不受 Consumer 优先级、前序消费者是否终止链路的影响。Observer 是独立事件分支，接收事件不表示抢占消息处理权。
- **Consumer + `DirectionInbound`**：仅负责回复决策和任务入队。插件元数据 `Priority` 设为 `math.MaxInt32`，使其尽可能排在其他消费者之后；Frame 按数值从小到大排序，同优先级按插件 ID 排序。元数据 `Next=false`。任务成功入队后返回 `handled=true`，阻止后续消费者；队列满或同步策略筛选未选中时返回 `false`。

最低优先级只影响入站 Consumer，不影响 Observer。若前序 Consumer 以 `handled=true, Next=false` 结束链路，Pig 不会为该入站消息启动回复，但 Observer 仍把该消息写入上下文；若前序 Consumer 要求继续，Pig 仍可能得到回复机会。部署配置不得将 Pig Consumer 调整到更早的位置或把 `Next` 覆盖为 `true`。

Consumer 的路由语义如下：

- 若前序 Consumer 返回 `handled=true` 且 `Next=false`，Frame 结束消费链，Pig 的 Consumer 不会收到该消息；独立 Observer 仍可见该事件并更新上下文。
- 若前序 Consumer 的 `Next=true`，Frame 按既有语义继续向后路由；PiG 仍可能收到该消息。最低优先级只能保证排在前面，不能覆盖其他插件显式要求继续传播的设置。
- Pig 不实现重复事件去重；Core 负责事件去重。Observer 与 Consumer 的同一事件回调通过 Event ID 关联上下文记录与待回复任务，Event ID 不用于构建第二套去重逻辑。
- `OnObserve` 将所有消息同步追加到有序会话日志，不做模型推理；`OnConsume` 只处理入站事件、点名及可同步完成的概率筛选，并将需异步判断的任务入队，不等待 SystemOne 或模型网络请求。
- 任务成功入队后立即返回 `handled=true`，表示 PiG 接管本消息并阻止后续消费者；队列满或消息不符合策略时返回 `false`。

当前 Frame 对单次 Consumer 回调设置 10 秒 deadline。SystemOne 意图判断和模型推理放在 Worker 中执行；由于任务入队后消息已被 Pig 接管，即使异步意图判断判定不回复或调用失败，也不会重新交还给消费者链。该语义避免慢请求阻塞 Frame，但可能产生“已接管、最终不回复”的结果。Observer 和 Consumer 可能并发处理同一入站事件；Worker 必须等待该事件进入会话上下文后再调用 Session，避免竞态和重复写入。

### 5.3 消息观察与会话识别

1. Observer 接受全部消息类型和入站/出站方向，不按系统提示、撤回通知、命令或消息载荷类型做排除。可解析会话目标的消息进入对应会话上下文；无可解析会话目标但仍有消息载荷的事件进入账号级观察日志，不伪造聊天会话。
2. 只有入站 Consumer 可以触发 Agent 回复。出站消息（包括 Pig 自己和其他插件发送的消息）只更新上下文，不再次触发回复。
3. 群聊以群联系人标识作为会话键，以 `Message.Member` 中成员标识作为发言者；私聊以对端联系人标识作为会话键。昵称只作显示信息，不作主键。
4. `/pig` 管理命令由 Frame 的命令路由和宿主管理员权限处理；Observer 仍可记录该消息，但它不会因此作为普通 Agent 回复任务进入 Consumer 链。
5. Core 已负责重复事件去重，Pig 不再维护事件去重缓存。Event ID 仅用于将 Observer 写入记录与 Consumer 待处理任务关联，以及日志诊断。
6. Observer 与 Consumer 属于同一事件的并发分支。会话写入层按会话串行，Consumer 创建的回复任务须等待对应入站事件已写入上下文；不能把 Observer 事件和 Consumer 输入各追加一次。
7. Observer 持久化失败或上下文队列饱和时不阻塞消费者链，应记录可诊断错误；对应回复任务不得在缺失当前事件的上下文上运行。SDK 未提供 Observer 自动重放保证，因此在存储故障期间可能出现上下文缺口。

所有可解析会话的观察消息进入 `state/conversations/` 下对应会话的持久化日志，并在后续模型请求上下文可见。每条日志保留源事件 ID、消息方向、类型、时间、会话/发言者标识、文本和媒体元数据，不保存原始协议载荷或媒体正文。PiG Session 记录实际 Agent 用户/助手轮次，并通过固定 PiG 版本的 `SendCustomMessage` 将其他插件出站消息及未触发回复的入站消息提供给模型。Event ID 只用于记录关联，不用来筛掉消息。Pig 自己的出站消息与对应 PiG 助手回复只保存/投影一次；通过发送回执及出站消息 ID 建立来源关联，不使用文本匹配。

`OnConsume` 使用事件回调的 context 完成复制和排队即可。队列 Worker 使用独立于短期回调的插件生命周期 context，不能保留并使用回调返回后即会取消的事件 context。

### 5.4 队列与并发

- 使用有界全局任务队列和按会话串行执行；Observer 持久化与 Consumer 回复任务通过 Event ID 屏障关联；不同会话可并行。Frame 事件分支可能并行调度，若无法从载荷恢复源顺序，不承诺超出 SDK 契约的全局时间顺序。
- 队列满时不阻塞 Frame Consumer 回调，不创建无限 goroutine；拒绝接管该事件并返回 `handled=false`，记录事件 ID、会话键和原因，不记录完整消息正文。
- 每次模型调用、意图请求、CDN 下载均有独立超时和大小上限；Worker 在插件禁用/卸载时取消运行并关闭资源。
- 对外发送只在拿到有效的最终文本回复后发生。PiG `Session.Send` 的返回错误不一定代表 Provider 推理错误，需同时检查最终助手消息的停止原因/错误字段。
- 对发送结果不确定的请求不盲目重试，避免重复回复；只有 SDK/Frame 明确提供可安全重试的语义后再加自动重试。

## 6. 群聊回复策略

### 6.1 配置范围与默认值

策略解析顺序为：**单群覆盖 > 全局群聊默认 > 插件安全默认值**。私聊使用独立设置，不应用群聊概率或意图识别。

群聊默认策略为：到达 Pig Consumer 且 Runtime 可用时，点名消息必定进入回复任务；未点名时若群配置允许且 SystemOne API 已配置则先询问 SystemOne，判定不需要回复时跳过，判定需要时回复；SystemOne 未配置或请求不可用时按群概率兜底。安全默认概率为 `0%`；未配置 API 时未点名消息默认不回复。私聊默认将到达 Pig Consumer 的所有入站消息交给 Agent，不要求点名或概率筛选；宿主管理员可关闭私聊 Agent。系统过载、持久化失败或模型不可用仍可能导致最终无法回复。

### 6.2 策略定义

群聊入站消息按固定顺序决策：

1. **点名优先**：结构化提及机器人账号、引用机器人发送的消息、拍一拍目标为机器人账号，或正文匹配机器人名称/别名时，必定进入回复任务，不调用 SystemOne，也不再经过概率过滤。引用其他成员的消息或拍一拍其他成员不算点名。
2. **意图识别**：未点名且当前群启用意图判断、SystemOne API 配置完整时，调用 Decision Model 判断当前消息是否需要回复。正向结果进入回复任务；负向结果不回复，不再应用概率。
3. **概率兜底**：未点名且群关闭意图判断、SystemOne 未配置，或 SystemOne 请求超时、限流、错误响应、无效 JSON 等不可用时，以当前群配置的 `0–100%` 概率决定是否回复。

未点名且没有可提交给 SystemOne 的文本正文时不发送空请求，按意图 API 不可用处理并使用概率兜底；若媒体消息包含结构化机器人提及，仍走点名必回路径。

概率 `0%` 永不选择，`100%` 每次选择；Core 负责事件去重，Pig 不以概率采样替代事件去重。点名检测优先匹配 SDK 提及目标与机器人账号标识；文本匹配使用管理员配置的名称/别名，未配置时读取机器人自身昵称。名称匹配需做 Unicode 规范化并定义标点/边界规则，避免误中相似子串。

### 6.3 点名识别

- 对消息中可用的结构化 `Text.Reminds` 提及目标与机器人账号标识比较。
- 对 `Quote.Sender.Username` 与机器人账号标识比较；引用机器人发送的消息算作点名，引用其他成员消息不算。
- 对 `Pat.To` 与机器人账号标识比较；群消息拍到其他成员时仍按普通未点名群消息处理。
- 对文本正文匹配管理员配置的名称/别名；若未配置，则通过联系人能力 `List` 从已加载联系人中读取 `TypeSelf` 机器人的昵称。`GetOwner` 返回的是宿主管理员，不能作为机器人昵称来源。
- 允许配置多个别名，并统一大小写、全半角、标点和中文相邻字符的规范化规则；不根据人格文件内容自动扩充名称。
- 非文本消息没有正文别名可供匹配；若该消息载荷包含结构化机器人提及，仍按点名处理。其他媒体内容由 Agent 按需读取，不在 Consumer 回调中下载。

### 6.4 SystemOne 适配器

将意图判断隔离为 `IntentClassifier` 接口。首期适配阿里云百炼 SystemOne Decision Model API，API Key 通过管理员配置的环境变量提供：

- 请求：`POST https://{WorkspaceId}.{region}.maas.aliyuncs.com/compatible-mode/v1/systemone`，中国内地北京区域示例为 `https://{WorkspaceId}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone`。
- 请求头：`Authorization: Bearer <DASHSCOPE_API_KEY>` 和 `Content-Type: application/json`。
- 请求体必须包含 `model`、`state`、`questions`。稳定版模型使用 `decision-model`；以一个 `noul` 问题询问是否需要回复：

```json
{
  "model": "decision-model",
  "state": {"conversation_type": "group", "message": "当前群消息文本"},
  "questions": {
    "should_reply": {
      "type": "noul",
      "instructions": "当前消息是否需要机器人在群聊中回复？",
      "criteria": {"true": "需要回复", "false": "不需要回复"}
    }
  }
}
```

- 响应在 `answers.should_reply.noul` 返回 `P(yes)`，范围为 `0..1`；`0.5` 及以上视为需要回复，低于 `0.5` 视为不需要回复。例如：`{"answers":{"should_reply":{"type":"noul","noul":0.91}}}`。
- `state` 默认只发送当前消息正文和必要的会话类型；不发送群/联系人 ID、历史记录、图片或文件，除非管理员明确开启并知悉额外的数据披露。点名已命中时不调用 API。
- 请求超时、响应超限、非成功状态码（含 `429`）、缺字段、非法概率和解析错误均作为“不可用”，随后走概率兜底；不因错误响应把消息判为负向，也不进行无界重试。并发和请求速率受本地上限及账号配额约束；阿里云配额以账号和区域实际配置为准。
- 不向日志打印 API Key、完整请求头或原始消息正文。管理员启用前须知悉当前消息文本将被发送给阿里云百炼处理。

## 7. PiG Runtime、MCP、Skills 与会话

### 7.1 PiG 集成方式

使用 `github.com/MichaelKinsy/PiG` 公开 Go SDK 内嵌 Agent，而非通过子进程启动 CLI/RPC，也不将独立 GoClaw、PicoClaw 等完整产品作为本插件的运行时服务。插件通过 PiG Runtime 创建和管理 Session；为 PiG 注册的 Golem 工具直接闭包调用本插件已注入的 `message.Ability`、`cdn.Ability` 等能力。

实现固定使用 `github.com/MichaelKinsy/PiG v0.8.0`，编译验证了 Runtime、Session、外部消息投影、自定义工具和系统提示更新 API。尚未以真实 Provider 完成端到端模型调用及目标部署环境的体积、内存和 Windows preview 验证；升级 PiG 或发布前仍需完成部署验证。

PiG SDK 本身不提供本设计所需的 Web Dashboard。首期管理面只有 `/pig` 命令；浏览器管理面板留待后续决定，届时仍作为同一插件进程内的可选功能，不拆分独立 Agent Runtime 或桥接插件。

进程启动时构造共享 `AgentSessionServices` 和 `coding.Runtime`，解析 Provider/模型配置；会话首次需要时创建 PiG Session，后续消息复用对应会话 Session。插件停用或卸载时关闭各 Session、Runtime 及服务资源。

### 7.2 数据目录布局

默认根目录为插件可执行文件所在目录下的 `data/pig/`；当插件可执行文件直接部署在 `plugins/` 中，即为 `plugins/data/pig/`。特殊部署允许通过 `GOLEM_PLUGIN_DATA_DIR` 覆盖默认值；启动时规范化绝对路径。

```text
plugins/data/pig/
├── agent/
│   ├── auth.json          # Provider 凭据（如选用文件凭据）
│   ├── models.json        # PiG Provider/模型注册
│   ├── settings.json      # PiG 设置
│   ├── mcp.json           # MCP Server 定义
│   ├── skills/            # PiG Skills：<skill>/SKILL.md
│   └── sessions/          # PiG 持久化会话 JSONL
├── personas/
│   ├── default.md
│   └── <persona-id>.md
├── emojis/library.db      # 原生表情元数据库
├── memory/
│   ├── global.md
│   ├── groups/<group-key>.md
│   └── private/<contact-key>.md
├── .env                  # 可选的密钥环境变量
├── .env.example          # 首次启动生成的示例
└── state/
    ├── events.jsonl       # 无法映射到会话的消息事件
    ├── conversations/     # Observer 消息日志，按会话分片追加
    ├── agent-turns/       # 已送入 PiG 的源事件索引
    ├── projected/         # 已投影到 PiG 的外部事件索引
    └── agent-messages/    # PiG 出站消息关联索引
```

目录解析必须以插件可执行文件所在 `plugins/` 为基准，避免依赖宿主从哪个工作目录启动；若运行环境有既定插件数据目录环境变量，应优先遵循宿主契约。MCP Server 定义、Skills、PiG auth/models/settings、PiG Session JSONL、人格和插件记忆都不得落到用户 home 或仓库当前目录。

初始化 PiG Services 时显式将 Agent Directory 和 CWD 指向 `plugins/data/pig/agent/`，PiG Session Manager 的 `sessionDir` 显式指向 `plugins/data/pig/agent/sessions/`。不得依赖 `coding.DefaultAgentDir()`、用户 home 或进程当前工作目录的默认值。Skills、MCP 等资源按 PiG 默认规则从这个专属 Agent Directory 发现；关闭上下文文件和主题自动发现，避免加载插件数据目录之外的指令或主题。

文件权限采用最小权限：类 Unix 系统为数据目录及敏感文件设置仅插件运行账号可读写；Windows 使用当前部署目录 ACL。凭据优先使用宿主环境注入或专用 secret 文件，不将密钥写入普通群聊命令、persona、memory 或日志。

插件首次启动时，仅在文件缺失时生成 `agent/models.json`、`agent/settings.json` 和 `.env.example`；不会覆盖管理员配置，也不接管 PiG 创建的 `auth.json`、`models-store.json`。模板提供 OpenAI 兼容 Provider 与 `gpt-4o-mini` 作为可编辑起点，`settings.json` 选择该 Provider/模型。插件在初始化 PiG Runtime 前加载数据根目录的 `.env`，支持常见 `KEY=VALUE`、`export KEY=VALUE`、单/双引号和行尾注释；不执行 shell 展开或命令。已有进程环境变量优先；修改模型、PiG 设置或 `.env` 后需重启插件。

默认 `.env.example` 包含 `PIG_MODEL_API_KEY` 和可选的 `SYSTEMONE_API_KEY`。PiG 的 `auth.json` 也可按其自身格式保存字面 API Key 或 `$ENV_VAR` 引用。模型配置中的 `cost` 以美元/百万 Token 为单位，供 PiG 估算 Token 使用成本；不会改变 API 实际计费或模型行为。模板价格为零，需由管理员按服务商当前价格填写，或保持零值不显示有效费用估算。

### 7.3 PiG Session 与长期记忆

- 一对一映射一个 Golem 会话键到一个 PiG Session；Session JSONL 落在 `agent/sessions/`，通过稳定 Session ID 扫描恢复。清理或重置前先关闭对应的活动 Session，不得在 PiG 打开文件时直接删除或改写其 JSONL。
- 每个 Session 保留该群/私聊的对话历史，不把多个群放进同一 transcript。
- PiG Session JSONL 是对话历史，不等同于可编辑的长期记忆。长期记忆单独存于 `memory/global.md`、`memory/groups/` 和 `memory/private/`；当前每个会话文件上限 32 KiB，不实现自动过期清理。
- 启动只建记忆目录。用户明确要求记住长期偏好或约定时，Agent 调用 `append_memory`，成功后才确认；需要回忆时调用 `read_memory` 或 `search_memory`。不逐条摘录闲聊或私密信息。追加工具只能写当前私聊/群的哈希命名文件，全局记忆对工具只读。
- 对长期记忆设置长度上限和管理员重置命令；当前追加写入不是事务或原子文件替换，也没有独立审计日志；记忆不可用时 Agent 仍可继续基础对话。

### 7.4 一次性提醒

- Agent 通过 `create_reminder` 创建提醒，只能提醒当前消息的发起人；私聊提醒发给发起人，群聊提醒回到创建提醒的原群并通过结构化 `Text.Reminds` @ 发起人，不私聊或广播到其他会话。
- 提醒记录保存在 `state/reminders.json`，包括编号、发起人、实际发送会话、群内 @ 名称、内容、触发时间和失败重试状态；旧版记录没有会话字段时标记为失败，避免将来源不明的群提醒误发到私聊。通过临时文件加原子替换持久化，不把提醒依赖绑定到 PiG Session 生命周期。
- 插件启用时启动独立调度 goroutine，每秒检查到期任务；禁用时等待其退出，已保存的提醒在再次启用后恢复，已过期的提醒会补发。
- 发送失败最多尝试 5 次并采用有界退避，之后保留失败状态供 Agent 查询和用户取消。消息发送能力不提供幂等键，因此在“发送成功但进程在清除提醒前崩溃”的极小窗口内无法保证严格恰好一次。
- Agent 可用 `list_reminders` 和 `cancel_reminder` 管理当前发起人的提醒；取消按目标用户校验，不能取消其他用户的提醒。最长提醒时间为一年，单条消息最多 1 KiB。

### 7.5 表情包记忆与复用

- Observer 不触发收藏。Consumer 选中消息后按需调用 `read_incoming_media`，它返回视觉内容，当前轮仅记录是否已成功读图，不为收藏另存一份原图。
- 默认 `owner_private` 只接受通过 `Contacts.GetOwner` 确认的管理员本人入站私聊；`private` 允许所有私聊，`all` 允许入站群聊，`off` 禁止新增。关闭收藏不影响聊天、检索或发送。工具端检查当前消息来源、附件编号、有效原生 MD5 和本轮读图状态，不接受模型指定来源。
- 符合策略且值得复用时，`save_incoming_emoji` 将情绪、含义、场景和描述保存到 `emojis/library.db`，不保存图片、CDN FileID 或 AES Key。表情 MD5 是主键，重复项不覆盖原分析、不占配额；按插件所在时区每个自然日最多新增 20 个，全库最多 500 个，达到上限拒绝新增，不淘汰旧项。
- 升级导入旧 `<sha256>.json` 中可用的表情 MD5 和分析，不需要配套 `.bin`，不占新增日配额，不删除原文件。没有有效表情 MD5 的旧条目不能转发，不纳入新库。
- `send_saved_emoji` 只接受库中编号，以表情 MD5 直接向当前会话发送原生表情；`forward_incoming_media` 可同样转发当前消息自带的有效 MD5，不必先收藏。
- 后续消息通过搜索表情库取得分析和编号；媒体引用严格限于当前事件及其直接引用，不能用后续文本消息读取已经失效的原始 CDN 引用。

### 7.6 statistics 聊天记录接入预留

后续计划建设 statistics 插件，以 SQLite 保存机器人接收的消息，并提供按联系人/群和时间范围读取聊天记录的能力。当前尚无该插件或稳定的 Golem 能力契约，因此 Pig 不假定 `statistics.record` 等能力名称，也不在首期依赖它。

statistics 聊天记录能力尚未实现；当前代码不包含 `ChatHistoryProvider`，也不访问 statistics 的 SQLite 文件。未来接入时须限定会话范围、时间跨度和条数，不把其他群记录混入当前会话。

### 7.5 Skills 与 MCP

- PiG Agent Directory 指向 `plugins/data/pig/agent/`，因此 Skills 放在 `agent/skills/`，MCP 配置放在 `agent/mcp.json`。
- 每个 Skill 按 PiG 约定使用独立目录及 `SKILL.md`；Agent 只加载 PiG 能发现且被管理员允许的 Skill。
- MCP Server 支持 stdio 或 HTTP 时，配置必须由管理员部署/修改，不允许群成员通过 prompt 注入服务器地址、启动命令或凭据。
- MCP Server 可能执行本机进程、访问网络并使用凭据；启用前按可信代码处理，限定可执行文件、环境变量、网络地址和暴露给模型的工具集合。
- 若 PiG 的 Agent Directory 还会自动加载额外的用户级/项目级资源，实施时必须关闭或显式重定向这些路径，保证本插件资源根目录可预测。

## 8. 消息、引用与媒体工具

消息本体由插件转换为简短、无 CDN 凭据的上下文；媒体只在 Agent 明确调用工具时读取。每轮附件编号覆盖当前消息及一层直接引用消息，不保存可跨轮复用的 CDN 凭据：

1. `read_incoming_media` 只接受本轮附件编号。图片和表情返回视觉内容；文件按需提取 UTF-8 文本和 DOCX/XLSX/PPTX；视频只返回封面；语音返回已有识别文本，没有识别文本时无法读取原始音频。
2. CDN ID、AES Key 不进入模型提示词。表情优先使用消息中的 `cdnurl`，若不提供 URL 则仅在存在 CDN ID 和 AES Key 时通过 Golem CDN metadata 下载；只有表情 MD5 的引用表情可按 MD5 转发，但无法下载预览或推断图像语义。URL 限制 HTTP(S) 默认端口、公网目标和有限重定向。
3. `forward_incoming_media` 可将当前消息或引用消息中的图片、文件、视频、语音、原生表情发送到当前会话。表情仅需表情 MD5；语音仅能复用已有消息载荷，不能生成或重新上传语音。
4. `send_workspace_media` 支持 Agent 工作区内的图片、视频和文件。路径必须是工作区相对路径；插件使用 `os.Root` 限制文件访问范围，媒体大小受 `max_media_bytes` 限制，发送目标固定为当前会话。媒体通过 SDK CDN 上传后再调用消息发送能力。
5. 当入站消息带引用时，最终文本回复和工具发送的媒体均附带该引用消息 ID。插件只向工具及提示词提供当前消息或直接引用消息，不开放任意消息 ID 查询。
6. `revoke_agent_message` 可撤回当前会话内已由发送回执登记为 PiG 所有的消息。省略编号时选最近一条；显式编号须仍属于当前会话的 PiG 消息，不能撤回他人消息。
7. 下载和上传有超时及大小上限；文件正文不写入本地缓存。解析器对文本、Office 解压和提取长度分别设限；PDF 暂不支持。
8. 图像理解依赖 Provider/模型支持多模态输入；视频封面不代表模型理解了完整视频。`NO_REPLY` 仍只在整条最终文本匹配时抑制文本发送。

当前支持读图、读文本/Office、读取视频封面、识别已提供的语音转写、转发当前或引用媒体、从工作区上传图片/视频/文件、引用回复及撤回 PiG 出站消息。读图结果可能随 PiG Session 持久化；PDF 提取、音视频转录和新语音上传尚未实现。

## 9. 人格与 `/pig` 管理命令

### 9.1 人格文件模型

- 人格定义为 `personas/<persona-id>.md`，内容是 Agent 的人格/行为指令，不包含 MCP 凭据或可执行脚本。
- 文件名使用受限 ID 字符集；禁止通过命令构造任意路径。启动和切换时校验文件存在、大小限制和编码。
- `default.md` 作为缺省人格；群可覆盖全局人格。切换人格后从下一条新消息开始生效，不追溯修改历史回复。
- 缺省人格应以自然、简洁的聊天表达为主，避免客服话术、默认 Markdown 和 coding agent 式任务汇报；同时不得虚构现实身份、经历或工具操作，对身份问题保持诚实。
- 一次回复最多发送两条文本消息；模型输出中的空行会被移除，超出两条的剩余非空行合并到第二条，避免把排版空白原样发到会话。
- 人格内容以系统级指令/上下文方式提供，不伪装成用户消息。固定版本 PiG 公开 `Session.Agent().SetSystemPrompt`；实现保留现有历史，并从下一轮更新系统提示。

### 9.2 命令建议

`/pig` 命令根及其全部子命令设置为 SDK `ScopeOwner`，只允许宿主管理员操作，不使用群主或群管理员身份授权。配置变更通过 `plugin.Config[settings]` 校验、持久化：

| 命令 | 用途 |
| --- | --- |
| `/pig status` | 查看插件、PiG Runtime、当前会话策略/人格和 SystemOne 可用状态；不显示密钥。 |
| `/pig policy show [group-id]` | 查看全局策略或指定群策略。 |
| `/pig policy probability <0-100> [group-id]` | 设置概率策略值。 |
| `/pig policy intent <on\|off> [group-id]` | 为全局默认或指定群启用/关闭 SystemOne 意图判断；关闭或不可用时使用概率兜底。 |
| `/pig policy emoji [owner_private\|private\|all\|off]` | 查看或设置全局表情收藏来源；不更改群回复策略，也不删除已有收藏。 |
| `/pig mention [name...]` | 查看或设置机器人文本点名名称/别名；未配置时回退到机器人自身昵称，使用 `clear` 清空。 |
| `/pig persona list` | 列出数据目录中通过校验的人格 ID。 |
| `/pig persona use <persona-id> [group-id]` | 设置全局或指定群的活动人格；在群中省略群 ID 时默认操作当前群。 |
| `/pig memory reset [group-id\|all] [confirm]` | 清除指定群或当前会话的 PiG transcript 与长期记忆；重置全部会话时必须显式传入 `all confirm`。 |

在群聊中省略 `group-id` 时默认操作当前群；私聊中省略时操作全局默认或当前管理员私聊会话，具体按子命令定义。`memory reset` 不删除 Provider 凭据、MCP 配置、Skills 或人格文件；全量重置要求 `all confirm`。人格正文由 `personas/` 文件管理，密钥配置不提供普通聊天命令参数入口。

## 10. 配置模型

配置由插件 SDK 持久化；当前实现使用以下 TOML 字段：

```toml
private_enabled = true
emoji_collection = "owner_private" # private / all / off；也可通过 /pig policy emoji 查询或修改
mention_names = []
worker_count = 4
queue_capacity = 256
agent_timeout_seconds = 60
max_media_bytes = 10485760

[default_group]
probability = 0
persona = "default"
intent_enabled = true

[groups."room@chatroom"]
probability = 15
persona = "friendly"
intent_enabled = true

[systemone]
workspace_id = ""
region = "cn-beijing"
yes_threshold = 0.5
api_key_env = "SYSTEMONE_API_KEY"
```

校验要求：概率在 `0..100`；persona ID、机器人名称和 workspace/region 经过格式校验；SystemOne 阈值在 `0..1`；API 凭据或 workspace 信息缺失时视为不可用并回退到概率策略；队列、超时和媒体大小处于安全上限。当前没有自动清理 Session、观察日志或记忆的保留任务。配置应用失败时保留最后一份有效设置。

## 11. 生命周期与错误处理

- 插件启动/加载：解析数据目录，创建必要目录，装载配置与人格索引，初始化 PiG services/runtime；Provider 缺配置时允许插件加载，但状态显示不可用。SystemOne 缺配置时跳过意图判断并使用概率兜底。
- 启用：启动有界 Worker、会话注册表和提醒调度器；禁用时取消并等待 Worker 与调度器退出，提醒状态保存在磁盘。
- Observer 回调：将所有方向和类型的消息同步追加到会话日志，不做事件去重或模型调用；日志写入暂为同步磁盘 I/O。
- Consumer 回调：只接收入站事件；点名、私聊自动回复或概率命中时快速入队。需异步 SystemOne 判断时也先入队；入队成功立即返回 `handled=true`，不在 Frame 回调中等待网络请求。
- Worker：等待当前事件进入上下文，解析群策略，运行 SystemOne/概率兜底，构造 PiG 输入和媒体工具，运行 Session，校验最终回复并通过消息/CDN 能力发送。
- 禁用/卸载：禁用时取消 Worker context 并等待调用方提供的截止时间；卸载时取消 Runtime context，关闭 Session 和 Runtime。排队但尚未执行的任务会在禁用时丢弃；单会话重置只使该会话的旧任务失效，全局重置使所有旧任务失效。
- 对外部 API 和 Provider 错误做结构化分类；日志记录会话哈希、事件 ID、策略结果、耗时和错误类别，不记录密钥、完整 Prompt、媒体内容或群聊全文。

## 12. 安全、隐私与资源限制

- 群聊输入、附件、MCP 返回值和记忆文件都视作不可信内容；提示词本身不是权限边界，工具仍按 PiG 默认授权行为执行。
- PiG 面向 coding agent；按管理员决定保留固定版本 PiG 的默认 shell、文件读写等工具行为。群聊内容可能促使 Agent 使用这些工具，工具调用权限与 Golem 插件进程运行账号相同，`plugins/data/pig/` 不是沙箱边界。
- 只向模型提供当前消息或一层直接引用中确实存在的媒体引用；不接受模型任意指定 CDN URL。工作区发送工具仅能读取 Agent 工作区内文件，并固定发送到当前会话。
- SystemOne 是外部数据处理方；仅对启用意图判断且已配置 API 的群发送当前未点名消息正文和会话类型，不默认发送联系人/群 ID、历史、图片或文件。
- PiG 默认工具、MCP 和记忆工具均按管理员配置启用；MCP 服务器须由管理员配置并按可信代码管理，群聊消息和附件仍视为不可信输入。
- 配置并测试请求超时、最大消息长度、最大媒体字节数、队列容量、并发数、会话历史/记忆长度和临时文件 TTL。
- 数据文件可能包含群聊隐私、模型凭据和工具令牌；部署备份、迁移和清理时保持相同的访问控制。

## 13. 验收标准

1. `topic.MessageAll` Observer 观察到所有方向/类型的消息；最低优先级入站 Consumer 不会启动已被前序消费者接管的回复，但消息仍进入上下文；入队成功后停止后续消费链。
2. 出站消息、系统提示、管理命令、其他插件已消费的入站消息均不会触发额外 Agent 回复；PiG 自身回复不在上下文中重复追加。
3. 同一群的消息写入和回复按 Frame 交付顺序串行，不同会话可并行；队列饱和时不阻塞 Frame 且有诊断日志。
4. 提及机器人、引用机器人消息或拍到机器人时必回；引用其他成员消息、拍到其他成员不作为点名；未点名时 SystemOne 正向回复、负向跳过、未配置/不可用时按概率兜底；概率 `0%`、`100%` 和单群覆盖均符合规则。
5. 点名识别支持结构化提及、配置名称/别名和机器人昵称回退，且相似子串不误命中。
6. 图片、文件和视频封面只在调用工具时下载；Reader 会关闭，超限和无效 CDN metadata 安全失败。文本/Office 可按需提取；PDF 和音视频转录尚未实现。
7. `/pig memory reset` 清理指定范围的 PiG transcript 与长期记忆；当前不执行会话、记忆或媒体缓存自动过期清理；statistics 历史能力未接入。
8. 一个群的人格、消息上下文和长期记忆不会泄露给其他群；人格切换保留历史并从下一轮生效。
9. PiG 的 MCP、Skills、模型认证、设置和会话文件都可从 `plugins/data/pig/` 读取/持久化；切换工作目录或重启后仍定位到同一数据根和群会话。
10. 管理命令由 Frame 宿主管理员权限保护，非法配置/persona ID 被拒绝且不会破坏最后有效配置。
11. Agent 对最终 `NO_REPLY` 不发送文本消息；创建提醒可以在 PiG Session 结束后到期主动私聊发起人，或回原群 @ 发起人。
12. 引用图片、表情、文件和视频附件可用本轮编号读取或转发；Agent 工作区媒体可上传到当前会话，原生表情通过 MD5 发送。
13. 回复引用消息时文本及媒体发送均带引用 ID；撤回工具只接受当前会话 PiG 消息 ID，省略 ID 时定位最近一条。

代码已基于锁定的 PiG v0.8.0 实现外部消息投影、出站回执关联、动态人格更新、会话级串行、引用消息媒体处理、常见媒体发送及撤回工具，并通过模块单元测试。真实 Provider 调用、Golem 环境中的媒体发送和语音转发仍需部署验证。

## 14. 结构整理与待实现能力

### 14.1 Go 包边界

根目录 `package main` 只启动进程。能力接线与领域逻辑分别放入下列平铺包，不引入 `internal/`：

| 包 | 职责 |
| --- | --- |
| `bot` | 组合 PiG、Golem 能力与领域包；持有生命周期、会话身份、工具和命令 |
| `policy` | 回复策略配置、验证、群策略解析、SystemOne 判断、点名与概率判断 |
| `conversation` | Observer 事件日志、消息关联索引、会话解析和哈希 |
| `media` | 当前/引用媒体校验、表情 CDN 请求、文本/Office 提取、图片 MIME 判断 |
| `memory` | 按会话隔离的长期记忆读写、搜索和重置 |
| `emoji` | 原生表情 SQLite 元数据库、迁移、去重、限额和搜索 |
| `reminders` | 一次性提醒记录、到期筛选和失败重试状态 |
| `storage` | Windows 与 Unix 原子文件替换 |

包间依赖保持单向；领域包内测试存储和规则，`bot` 包测试跨能力的调用与授权，不依赖第二个插件或独立 Agent 服务。

### 14.2 尚未实现

- **PDF 文本提取**：当前保持显式“不支持”。评估中发现常见轻量 PDF reader 缺少足够的流量/解压资源约束；`pdfcpu` 有更强的解析限制，但没有可直接替代当前 Office 提取器的纯文本接口。为避免将不受限解析器放进处理不可信群附件的插件进程，本轮不加入不可靠的捷径。后续需选定同时具备页数、解析时间、解压总量限制及 Unicode 字体映射的实现，再补功能和恶意样本测试。
- **新语音发送与原始语音转录**：当前 Golem SDK 未公开语音 CDN 上传/下载方法；已有识别文本可供 Agent 使用，已有语音可尝试原消息转发。需要宿主能力扩展或外部语音服务契约才能生成、读取新语音。
- **statistics 历史接入**：没有已发布的聊天记录读取能力和稳定契约，因此不直接访问其他插件数据库。
- **Web 管理页面**：本期通过 `/pig` 管理；新增页面还需要管理员认证、监听地址、权限和关闭生命周期设计。
- **自动数据保留/清理**：会话日志、PiG transcript 和记忆仍由 `/pig memory reset` 显式清理。自动删除涉及保留期限与数据丢失策略，未擅自设置默认期限。
- **真实 Provider 与资源验证**：单元测试覆盖策略、持久化和能力适配；真实模型服务调用、持续运行资源占用仍需在部署环境验证。

本轮完成包边界整理，并保持已有行为测试通过；没有将上述依赖宿主接口或可能破坏数据的工作伪装成已完成。

## 15. 参考资料

- PiG Go SDK：<https://www.pi-in-go.dev/docs/latest/sdk/>（明确支持在 Go 程序内创建和控制 Session，无需启动 CLI 子进程；PiG 仍为 0.x，实施时需固定版本）
- PiG 项目说明：<https://github.com/MichaelKinsy/PiG>（PiG 定位、支持平台及预稳定状态）
- PiG MCP：<https://www.pi-in-go.dev/docs/latest/mcp/>（`mcp.json` 结构、服务器配置与工具暴露）
- PiG Skills：<https://www.pi-in-go.dev/docs/latest/skills/>（`SKILL.md` 结构和 Agent Directory 发现规则）
- PiG Sessions：<https://www.pi-in-go.dev/docs/latest/sessions/>（会话持久化目录与 JSONL 格式）
- PiG Go SDK 扩展：<https://www.pi-in-go.dev/docs/latest/extensions/>（自定义工具、Session 扩展与扩展生命周期）
- PiG Agent 源码：<https://github.com/MichaelKinsy/PiG/blob/main/agent/agent.go>（当前源码的 system prompt 覆盖接口；正式实现仍应依据锁定版本的 API 核验）
- 阿里云百炼 Decision Model System One API：<https://help.aliyun.com/en/model-studio/decision-model-api>（endpoint、Bearer API Key、`state`/`questions` 请求结构和 `noul` 概率响应）
- Golem SDK 当前插件示例：`golem-plugin-example/main.go`、`golem-plugin-hello/main.go`
- Golem SDK 消息主题与路由约定：`../golem-sdk/topic/message.go`、`../golem-sdk/topic/topic.go`
- Golem SDK CDN 能力：`../golem-sdk/business/cdn/ability.go`
