# 定时任务插件

插件按五字段 Cron 表达式或 `@descriptor` 定时调用其他插件暴露的能力，并把 `text/plain` 或 `application/json` 结果作为文本消息发送给联系人。

## 命令

```text
/cron add <name> <schedule> -c <capability> -t <target>... [-p <json>]
/cron edit <name> [-s <schedule>] [-c <capability>] [-t <target>...] [-p <json>]
/cron remove <name>
/cron list
```

- `add`、`edit`、`remove` 仅管理员可用，`list` 对所有会话开放
- `schedule` 支持五字段表达式和 `@every`、`@daily` 等 descriptor，不支持秒字段
- `target` 可重复指定，默认按 username 查找，也支持 `username::`、`nickname::` 和 `remark::` 选择器
- `params` 是传给目标能力的 JSON 对象；省略时发送空对象 `{}`
- 插件通过 SDK `Config.Update` 保存计划，配置由 Frame 管理，不写插件私有文件
- 计划启用期间运行；插件停用或配置重载时会取消并等待在途调用

聊天命令里的 JSON 双引号需要转义，例如：

```text
/cron add digest "0 8 * * *" -c statistics.query_messages -t "remark::测试群" -p {\"conversation\":\"12345@chatroom\",\"limit\":10}
```

## 能力约定

插件以 `application/json` 调用目标能力。能力返回格式为 `text/plain` 或 `application/json` 时，载荷会原样作为文本发送；其他格式或空载荷不会发送。每个目标的执行超时为 30 秒，失败写入统一日志，不自动重试。

配置默认时区为 `Asia/Shanghai`，最多 32 个计划，每计划最多 16 个投递目标。
