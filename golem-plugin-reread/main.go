package main

import (
	"context"
	"log/slog"
	"os"
	"sync"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
	"google.golang.org/protobuf/proto"
)

type rereadPlugin struct {
	Messages message.Ability

	mu    sync.Mutex
	rooms map[string]roomState
}

type roomState struct {
	last        messageSignature
	hasLast     bool
	repeated    messageSignature
	hasRepeated bool
	pending     bool
}

type messageSignature struct {
	topic   string
	content string
	emoji   *messagetype.Emoji
}

func (*rereadPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          "reread",
		Name:        "群聊复读机",
		Description: "群内连续出现两条相同的文本或表情时复读一次",
		Priority:    0,
		Next:        false,
	}
}

func (*rereadPlugin) Subscriptions() []*plugintype.Subscription {
	inbound := messagetype.DirectionInbound
	return []*plugintype.Subscription{
		{Topic: topic.MessageText, Mode: plugintype.SubscribeModeConsumer, Direction: &inbound},
		{Topic: topic.MessageEmoji, Mode: plugintype.SubscribeModeConsumer, Direction: &inbound},
	}
}

func (instance *rereadPlugin) OnConsume(ctx context.Context, event *eventtype.Event) bool {
	if event == nil || (event.GetTopic() != topic.MessageText && event.GetTopic() != topic.MessageEmoji) {
		return false
	}

	incoming := event.GetMessage()
	if incoming == nil || incoming.GetDirection() != messagetype.DirectionInbound {
		return false
	}
	if incoming.GetType() == nil || incoming.GetType().GetTopic() != event.GetTopic() {
		return false
	}
	sender := incoming.GetSender()
	if sender == nil || sender.GetType() != contacttype.TypeChatroom || sender.GetUsername() == "" {
		return false
	}
	if instance.Messages == nil {
		slog.ErrorContext(ctx, "群聊复读失败", "error", "消息能力未注入")
		return false
	}

	current := messageSignature{
		topic:   event.GetTopic(),
		content: incoming.GetContent(),
	}
	if current.topic == topic.MessageEmoji {
		current.emoji = incoming.GetEmoji()
	}

	instance.mu.Lock()
	if instance.rooms == nil {
		instance.rooms = make(map[string]roomState)
	}
	state := instance.rooms[sender.GetUsername()]
	if state.hasLast && sameMessage(state.last, current) {
		if state.pending || (state.hasRepeated && sameMessage(state.repeated, current)) {
			instance.mu.Unlock()
			return false
		}
		state.repeated = current
		state.hasRepeated = true
		state.pending = true
		instance.rooms[sender.GetUsername()] = state
		instance.mu.Unlock()

		_, err := instance.Messages.Send(ctx, &messagetype.Message{
			Type:     incoming.GetType(),
			Receiver: sender,
			Content:  incoming.GetContent(),
			Data:     incoming.GetData(),
		})
		if err != nil {
			instance.mu.Lock()
			state = instance.rooms[sender.GetUsername()]
			if state.pending && state.hasRepeated && sameMessage(state.repeated, current) {
				state.pending = false
				state.hasRepeated = false
				instance.rooms[sender.GetUsername()] = state
			}
			instance.mu.Unlock()
			slog.ErrorContext(ctx, "群聊复读失败", "error", err)
			return false
		}

		instance.mu.Lock()
		state = instance.rooms[sender.GetUsername()]
		if state.pending && state.hasRepeated && sameMessage(state.repeated, current) {
			state.pending = false
			instance.rooms[sender.GetUsername()] = state
		}
		instance.mu.Unlock()
		return true
	}

	instance.rooms[sender.GetUsername()] = roomState{last: current, hasLast: true}
	instance.mu.Unlock()
	return false
}

func sameMessage(left, right messageSignature) bool {
	if left.topic != right.topic || left.content != right.content {
		return false
	}
	if left.topic != topic.MessageEmoji {
		return true
	}
	if left.emoji == nil || right.emoji == nil {
		return left.emoji == nil && right.emoji == nil
	}
	return proto.Equal(left.emoji, right.emoji)
}

func main() {
	if err := plugin.Serve(&rereadPlugin{}); err != nil {
		slog.Error("插件启动失败", "error", err)
		os.Exit(1)
	}
}
