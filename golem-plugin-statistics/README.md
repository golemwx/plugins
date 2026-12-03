# statistics 消息统计插件

独立 module `github.com/golemwx/plugins/statistics`。插件以观察者模式订阅 SDK
的 `topic.MessageAll`，把实际投递到插件的所有消息保存到自己的 SQLite 数据库，
并通过跨插件能力提供统计与历史查询。数据库使用纯 Go 的 `modernc.org/sqlite`，
不依赖 CGO。

## 行为

- 只声明观察者订阅，不参与消费者链，不影响消息路由或会话租约
- 收到文本、图片、语音、撤回等消息主题时保存完整 SDK protobuf 消息及会话、
  发言者、方向、正文、主题、事件编号和消息时间等索引字段
- 群消息按群 username 归档，发言者使用群成员 username；私聊消息按对端 username
  归档，机器人发出的消息归到接收方会话并以机器人作为发言者
- 使用 Frame 事件 ID 去重；事件未提供 ID 时仍保存消息
- 群成员缺失、时间戳缺失或消息 ID 为零不会丢弃消息；无法归属会话的记录仍保留，
  但不能按会话查询
- 观察者队列未投递的消息不在插件统计范围内

## 命令

- `/statistics rank <conversation> [count]`：查看会话成员消息排行，默认前 10 名
- `/statistics detail <conversation> <actor>`：查看成员消息数量及首末时间
- `/statistics history <conversation> [count]`：查看最近消息，默认 10 条

`count` 范围为 1-100。排行和详情统计所有消息类型，不限于文本消息。

## 跨插件能力

### `statistics.query_messages`

保持旧版调用契约，用于按会话分页获取消息正文。请求与结果格式均为
`application/json`，请求字段严格校验，未知字段会被拒绝：

```json
{
  "conversation": "12345@chatroom",
  "limit": 100,
  "actor": "wxid_alice",
  "since": "2026-11-29T00:00:00Z",
  "cursor": "0"
}
```

`conversation` 必填；`limit` 必须在 1-1000；`actor`、RFC3339 格式的 `since` 和
十进制偏移游标 `cursor` 可选。单页最多返回 200 条，按时间正序排列。应答维持旧
格式：`items` 中包含 `message_id`、`conversation`、`actor`、`created_at` 和完整
`text`，并通过 `next_cursor` 提供下一页游标。该兼容能力将消息正文映射到 `text`，
不只筛选文本消息主题。

### `statistics.query_records`

使用相同请求字段和分页规则，返回 `event_id`、`topic` 等索引字段，以及 `message`
字段中的完整 protobuf JSON。应答载荷遵循 SDK 的 `capability.MaxPayloadBytes` 上限；
超限时返回 `ResourceExhausted`，调用方可缩小页大小或改用兼容能力。

调用方通过 SDK 的 `capability.Ability` 按能力名路由，不依赖提供者插件 ID 或数据库
路径。调用方应只请求必要会话和时间范围，并正确处理空页及 `next_cursor`。

## 数据与构建

- 默认数据库路径为插件可执行文件同级 `data/statistics/messages.db`
- 设置 `GOLEM_PLUGIN_DATA_DIR` 可指定插件数据目录；插件会创建目录并将数据库文件
  权限设为 `0600`，Windows 部署还应通过目录 ACL 限制访问
- 卸载插件时关闭 SQLite 连接，重新加载或重启后从同一数据库恢复历史
- 在本目录执行 `go test ./...` 测试，或从插件合集目录执行 `task build:statistics`

消息正文、原始数据和 protobuf 字段可能包含个人信息；应按生产数据保护要求限制
插件数据目录的访问权限和备份范围。
