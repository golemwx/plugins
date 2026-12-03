package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/session"
	"github.com/golemwx/sdk/topic"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	commandtype "github.com/golemwx/sdk/types/command"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
	sessiontype "github.com/golemwx/sdk/types/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// instancePlugin 展示插件事件、命令、租约、消息与能力调用入口
type instancePlugin struct {
	Messages message.Ability    // 消息发送能力
	Sessions session.Ability    // 当前插件持有的会话租约能力
	Caller   capability.Ability // 对其他插件的全局能力调用
}

// Metadata 声明较低的消费者优先级，让未被租约接管的文本先由 hello 处理
func (instance *instancePlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          "example",
		Name:        "实例示例插件",
		Description: "演示观察者、消费者、命令、会话租约、消息回复与能力调用",
		Priority:    100,
		Next:        false,
	}
}

// Subscriptions 订阅文本消息及系统事件的观察投递和文本消息消费
func (instance *instancePlugin) Subscriptions() []*plugintype.Subscription {
	return []*plugintype.Subscription{
		{Topic: topic.MessageText, Mode: plugintype.SubscribeModeObserver},
		{Topic: topic.SystemAll, Mode: plugintype.SubscribeModeObserver},
		{Topic: topic.MessageText, Mode: plugintype.SubscribeModeConsumer},
	}
}

// OnObserve 记录独立观察到的事件，不影响消费者链
func (instance *instancePlugin) OnObserve(ctx context.Context, event *eventtype.Event) {
	slog.InfoContext(ctx, "观察到插件事件", "topic", event.GetTopic(), "event_id", event.GetID())
}

// OnConsume 处理租约路由到本插件的入站文本消息
func (instance *instancePlugin) OnConsume(ctx context.Context, event *eventtype.Event) bool {
	if event.GetTopic() != topic.MessageText {
		return false
	}

	incoming := event.GetMessage()
	if incoming == nil || incoming.GetDirection() != messagetype.DirectionInbound {
		return false
	}
	if err := instance.reply(ctx, incoming, "example received: "+incoming.GetContent()); err != nil {
		slog.ErrorContext(ctx, "示例插件回复失败", "error", err)
		return false
	}
	return true
}

// OnLeaseExpired 记录租约到期通知
func (instance *instancePlugin) OnLeaseExpired(ctx context.Context, lease *sessiontype.Lease) error {
	slog.InfoContext(ctx, "示例插件会话租约到期", "target", lease.GetTarget(), "lease_id", lease.GetID())
	return nil
}

// Commands 声明带独立前缀的示例命令树
func (instance *instancePlugin) Commands() any {
	return &commands{}
}

// reply 向来源消息所属的联系人或群发送文本回复
func (instance *instancePlugin) reply(ctx context.Context, source *messagetype.Message, content string) error {
	target := conversationTarget(source)
	if target == "" {
		return status.Error(codes.InvalidArgument, "来源消息缺少会话联系人")
	}
	_, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type:     &message.TypeText,
		Receiver: &contacttype.Contact{Username: target},
		Data:     &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	})
	return err
}

// conversationTarget 按消息方向取出联系人或群会话标识
func conversationTarget(source *messagetype.Message) string {
	if source == nil {
		return ""
	}
	if source.GetDirection() == messagetype.DirectionOutbound {
		return source.GetReceiver().GetUsername()
	}
	return source.GetSender().GetUsername()
}

// commands 提供统一的 /example 命令前缀
type commands struct {
	Example exampleCommands `cmd:"" name:"example" help:"实例插件演示命令"` // 示例插件命令
}

// exampleCommands 定义会话与能力相关子命令
type exampleCommands struct {
	Lease   leaseCommand   `cmd:"" help:"接管当前会话"`        // 申请当前会话租约
	Renew   renewCommand   `cmd:"" help:"续期已有会话租约"`      // 续期当前插件持有的租约
	Release releaseCommand `cmd:"" help:"释放已有会话租约"`      // 主动释放租约
	Call    callCommand    `cmd:"" help:"调用 hello 文本能力"` // 调用 hello 插件能力
}

// leaseCommand 保存租约时长参数
type leaseCommand struct {
	TTL time.Duration `arg:"" optional:"" default:"5m" help:"租约有效时长"` // 租约时长
}

// Run 为命令来源会话申请租约并回复租约信息
func (command *leaseCommand) Run(ctx context.Context, instance *instancePlugin, invocation *commandtype.Invocation) error {
	source := invocation.GetMessage()
	target := conversationTarget(source)
	if target == "" {
		return status.Error(codes.InvalidArgument, "命令来源缺少会话联系人")
	}
	lease, err := instance.Sessions.Acquire(ctx, target, command.TTL)
	if err != nil {
		return err
	}
	return instance.reply(ctx, source, fmt.Sprintf("lease acquired: %s (%s)", lease.GetID(), lease.GetTarget()))
}

// renewCommand 保存租约编号与续期时长
type renewCommand struct {
	ID  string        `arg:"" help:"租约编号"`                            // 待续期租约编号
	TTL time.Duration `arg:"" optional:"" default:"5m" help:"续期有效时长"` // 新租约时长
}

// Run 续期本插件持有的租约并回复新的到期信息
func (command *renewCommand) Run(ctx context.Context, instance *instancePlugin, invocation *commandtype.Invocation) error {
	lease, err := instance.Sessions.Renew(ctx, command.ID, command.TTL)
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation.GetMessage(), fmt.Sprintf("lease renewed: %s (%s)", lease.GetID(), lease.GetTarget()))
}

// releaseCommand 保存待释放的租约编号
type releaseCommand struct {
	ID string `arg:"" help:"租约编号"` // 待释放租约编号
}

// Run 释放本插件持有的租约并确认结果
func (command *releaseCommand) Run(ctx context.Context, instance *instancePlugin, invocation *commandtype.Invocation) error {
	if err := instance.Sessions.Release(ctx, command.ID); err != nil {
		return err
	}
	return instance.reply(ctx, invocation.GetMessage(), "lease released: "+command.ID)
}

// callCommand 保存传入 hello 能力的文本
type callCommand struct {
	Text string `arg:"" help:"传给 hello 能力的文本"` // 能力请求文本
}

// Run 调用 hello 能力并将结果回复到命令来源会话
func (command *callCommand) Run(ctx context.Context, instance *instancePlugin, invocation *commandtype.Invocation) error {
	result, err := instance.Caller.Call(ctx, &capabilitytype.Request{
		Name:    "hello",
		Format:  "text/plain",
		Payload: []byte(command.Text),
	})
	if err != nil {
		return err
	}
	if result == nil || result.GetFormat() != "text/plain" {
		return status.Error(codes.Internal, "hello 能力返回了无效结果")
	}
	return instance.reply(ctx, invocation.GetMessage(), string(result.GetPayload()))
}

// main 构造并启动示例插件
func main() {
	if err := plugin.Serve(&instancePlugin{}); err != nil {
		slog.Error("示例插件启动失败", "error", err)
		os.Exit(1)
	}
}
