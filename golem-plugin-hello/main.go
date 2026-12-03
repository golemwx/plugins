package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// helloPlugin 提供 hello 能力并回复普通入站文本
type helloPlugin struct {
	Messages message.Ability // 消息发送能力
}

// Metadata 声明 hello 插件优先处理未被会话租约接管的文本
func (instance *helloPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          "hello",
		Name:        "Hello 示例插件",
		Description: "提供 hello 文本能力并消费普通文本消息",
		Priority:    10,
		Next:        false,
	}
}

// Subscriptions 声明普通文本消息消费者
func (instance *helloPlugin) Subscriptions() []*plugintype.Subscription {
	return []*plugintype.Subscription{{Topic: topic.MessageText, Mode: plugintype.SubscribeModeConsumer}}
}

// Capabilities 声明接收和返回 UTF-8 文本的 hello 能力
func (instance *helloPlugin) Capabilities() []*capabilitytype.Spec {
	return []*capabilitytype.Spec{{
		Name:        "hello",
		Description: "接收 text/plain UTF-8 文本，返回 hello, <input> from capability",
	}}
}

// OnCapability 将文本请求包装为 hello 能力结果
func (instance *helloPlugin) OnCapability(ctx context.Context, request *capabilitytype.Request) (*capabilitytype.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.GetFormat() != "text/plain" {
		return nil, status.Error(codes.InvalidArgument, "仅支持 text/plain")
	}
	return &capabilitytype.Result{
		Format:  "text/plain",
		Payload: []byte("hello, " + string(request.GetPayload()) + " from capability"),
	}, nil
}

// OnConsume 回复未被其他插件租约接管的入站文本
func (instance *helloPlugin) OnConsume(ctx context.Context, event *eventtype.Event) bool {
	if event.GetTopic() != topic.MessageText {
		return false
	}

	incoming := event.GetMessage()
	if incoming == nil || incoming.GetDirection() != messagetype.DirectionInbound {
		return false
	}
	if err := instance.reply(ctx, incoming, "hello, "+incoming.GetContent()+" from message"); err != nil {
		slog.ErrorContext(ctx, "hello 插件回复失败", "error", err)
		return false
	}
	return true
}

// reply 向来源会话发送文本消息
func (instance *helloPlugin) reply(ctx context.Context, source *messagetype.Message, content string) error {
	if source == nil {
		return status.Error(codes.InvalidArgument, "来源消息不能为空")
	}
	target := source.GetSender().GetUsername()
	if source.GetDirection() == messagetype.DirectionOutbound {
		target = source.GetReceiver().GetUsername()
	}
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

// main 启动 hello 插件并报告启动错误
func main() {
	if err := plugin.Serve(&helloPlugin{}); err != nil {
		slog.Error("hello 插件启动失败", "error", err)
		os.Exit(1)
	}
}
