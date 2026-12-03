package bot

import messagetype "github.com/golemwx/sdk/types/message"

// messageTask 保存异步处理所需的独立消息副本。
type messageTask struct {
	eventID             string               // Observer 与 Consumer 关联用事件 ID
	conversation        string               // 隔离 Agent 状态的会话键
	isGroup             bool                 // 是否为群聊消息
	mentioned           bool                 // 是否命中机器人点名
	useIntent           bool                 // 是否需要异步调用意图判断
	probabilitySelected bool                 // 是否已在 Consumer 中命中概率筛选
	resetEpoch          uint64               // 任务入队时的重置世代
	conversationEpoch   uint64               // 任务入队时的会话重置世代
	message             *messagetype.Message // 独立消息副本
}
