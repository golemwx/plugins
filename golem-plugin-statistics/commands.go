package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golemwx/sdk/business/message"
	commandtype "github.com/golemwx/sdk/types/command"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// commands 声明 /statistics 命令树
type commands struct {
	Statistics statisticsCommands `cmd:"" name:"statistics" help:"查询消息统计"` // 统计命令入口
}

// statisticsCommands 声明消息排行、详情和历史子命令
type statisticsCommands struct {
	Rank    rankCommand    `cmd:"" name:"rank" help:"查看会话成员发言排行"`  // 消息排行
	Detail  detailCommand  `cmd:"" name:"detail" help:"查看成员发言详情"`  // 成员详情
	History historyCommand `cmd:"" name:"history" help:"查看会话最近消息"` // 消息历史
}

// rankCommand 保存消息排行查询参数
type rankCommand struct {
	Conversation string `arg:"" name:"conversation" help:"群或私聊会话 username" validate:"required,max=256"`   // 会话标识
	Count        int    `arg:"" optional:"" default:"10" help:"返回成员数量，范围 1-100" validate:"min=1,max=100"` // 排行数量
}

// Run 查询并回复会话成员发言排行
func (command *rankCommand) Run(ctx context.Context, instance *statisticsPlugin, invocation *commandtype.Invocation) error {
	if instance.store == nil {
		return status.Error(codes.FailedPrecondition, "消息数据库未打开")
	}
	usages, err := instance.store.Rankings(ctx, command.Conversation, command.Count)
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation.GetMessage(), renderRankings(command.Conversation, usages))
}

// detailCommand 保存成员详情查询参数
type detailCommand struct {
	Conversation string `arg:"" name:"conversation" help:"群或私聊会话 username" validate:"required,max=256"` // 会话标识
	Actor        string `arg:"" name:"actor" help:"成员 username" validate:"required,max=256"`            // 成员标识
}

// Run 查询并回复成员的消息数量和首末时间
func (command *detailCommand) Run(ctx context.Context, instance *statisticsPlugin, invocation *commandtype.Invocation) error {
	if instance.store == nil {
		return status.Error(codes.FailedPrecondition, "消息数据库未打开")
	}
	usage, err := instance.store.MemberDetail(ctx, command.Conversation, command.Actor)
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation.GetMessage(), renderMemberDetail(command.Conversation, command.Actor, usage))
}

// historyCommand 保存消息历史查询参数
type historyCommand struct {
	Conversation string `arg:"" name:"conversation" help:"群或私聊会话 username" validate:"required,max=256"`   // 会话标识
	Count        int    `arg:"" optional:"" default:"10" help:"返回消息数量，范围 1-100" validate:"min=1,max=100"` // 消息数量
}

// Run 查询并回复会话最近的消息记录
func (command *historyCommand) Run(ctx context.Context, instance *statisticsPlugin, invocation *commandtype.Invocation) error {
	if instance.store == nil {
		return status.Error(codes.FailedPrecondition, "消息数据库未打开")
	}
	records, err := instance.store.History(ctx, command.Conversation, command.Count)
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation.GetMessage(), renderHistory(command.Conversation, records))
}

// reply 将命令执行结果发送回命令来源会话
func (instance *statisticsPlugin) reply(ctx context.Context, source *messagetype.Message, content string) error {
	if instance.Messages == nil {
		return status.Error(codes.FailedPrecondition, "消息发送能力未注入")
	}
	target := conversationTarget(source)
	if target == "" {
		return status.Error(codes.InvalidArgument, "命令来源缺少会话联系人")
	}
	_, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type:     &message.TypeText,
		Receiver: &contacttype.Contact{Username: target},
		Data:     &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	})
	return err
}

// conversationTarget 按消息方向返回命令回复目标
func conversationTarget(source *messagetype.Message) string {
	if source == nil {
		return ""
	}
	if source.GetDirection() == messagetype.DirectionOutbound {
		return source.GetReceiver().GetUsername()
	}
	return source.GetSender().GetUsername()
}

// renderRankings 格式化会话成员发言排行
func renderRankings(conversation string, usages []memberUsage) string {
	var output strings.Builder
	output.WriteString("消息排行（")
	output.WriteString(conversation)
	output.WriteString("）：")
	if len(usages) == 0 {
		output.WriteString("暂无记录")
		return output.String()
	}
	for index, usage := range usages {
		fmt.Fprintf(&output, "\n%d. %s：%d 条（最近 %s）", index+1, usage.Actor, usage.Count, formatTime(usage.Last))
	}
	return output.String()
}

// renderMemberDetail 格式化单个成员的消息统计
func renderMemberDetail(conversation, actor string, usage *memberUsage) string {
	if usage == nil {
		return fmt.Sprintf("会话 %s 中成员 %s 暂无记录", conversation, actor)
	}
	return fmt.Sprintf("会话 %s 中成员 %s 共 %d 条，首条 %s，最近 %s",
		conversation, actor, usage.Count, formatTime(usage.First), formatTime(usage.Last))
}

// renderHistory 格式化最近消息并保留完整消息正文
func renderHistory(conversation string, records []messageRecord) string {
	var output strings.Builder
	output.WriteString("最近消息（")
	output.WriteString(conversation)
	output.WriteString("）：")
	if len(records) == 0 {
		output.WriteString("暂无记录")
		return output.String()
	}
	for _, record := range records {
		actor := record.Actor
		if actor == "" {
			actor = "未知成员"
		}
		fmt.Fprintf(&output, "\n[%s] %s：%s（%s）",
			messageTypeLabel(record.Message), actor, record.Content, formatTime(record.CreatedAt))
	}
	return output.String()
}

// messageTypeLabel 返回消息的可读类型名称
func messageTypeLabel(message *messagetype.Message) string {
	if message.GetType() != nil {
		if description := message.GetType().GetDesc(); description != "" {
			return description
		}
		if messageTopic := message.GetType().GetTopic(); messageTopic != "" {
			return messageTopic
		}
	}
	return "消息"
}

// formatTime 将时间统一格式化为 UTC 展示
func formatTime(value time.Time) string {
	return value.UTC().Format("2006-01-02 15:04:05")
}
