package main

import (
	"context"
	"errors"
	"testing"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/topic"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
)

type messageRecorder struct {
	sent []*messagetype.Message
	err  error
}

func (recorder *messageRecorder) Send(_ context.Context, outgoing *messagetype.Message) (*messagetype.Receipt, error) {
	recorder.sent = append(recorder.sent, outgoing)
	if recorder.err != nil {
		return nil, recorder.err
	}
	return &messagetype.Receipt{}, nil
}

func (*messageRecorder) Revoke(context.Context, string, uint64) error {
	return nil
}

func TestSubscriptionsOnlyInboundTextAndEmoji(t *testing.T) {
	instance := &rereadPlugin{}
	subscriptions := instance.Subscriptions()
	if len(subscriptions) != 2 {
		t.Fatalf("订阅数 = %d, want 2", len(subscriptions))
	}

	wantTopics := map[string]bool{
		topic.MessageText:  true,
		topic.MessageEmoji: true,
	}
	for _, subscription := range subscriptions {
		if !wantTopics[subscription.GetTopic()] {
			t.Errorf("意外订阅主题 %q", subscription.GetTopic())
		}
		if subscription.GetMode() != plugintype.SubscribeModeConsumer {
			t.Errorf("订阅模式 = %v, want consumer", subscription.GetMode())
		}
		if subscription.Direction == nil || subscription.GetDirection() != messagetype.DirectionInbound {
			t.Errorf("订阅方向 = %v, want inbound", subscription.GetDirection())
		}
		delete(wantTopics, subscription.GetTopic())
	}
	if len(wantTopics) != 0 {
		t.Errorf("缺少主题订阅: %v", wantTopics)
	}
}

func TestOnConsumeRepeatsConsecutiveTextOnce(t *testing.T) {
	recorder := &messageRecorder{}
	instance := &rereadPlugin{Messages: recorder}
	first := textEvent("room-a", "早上好", messagetype.DirectionInbound)
	second := textEvent("room-a", "早上好", messagetype.DirectionInbound)
	third := textEvent("room-a", "早上好", messagetype.DirectionInbound)

	if instance.OnConsume(context.Background(), first) {
		t.Fatal("首条消息不应触发复读")
	}
	if !instance.OnConsume(context.Background(), second) {
		t.Fatal("第二条相同消息应触发复读")
	}
	if instance.OnConsume(context.Background(), third) {
		t.Fatal("同一消息不应重复复读")
	}
	if len(recorder.sent) != 1 {
		t.Fatalf("发送消息数 = %d, want 1", len(recorder.sent))
	}

	reply := recorder.sent[0]
	if reply.GetReceiver().GetUsername() != "room-a" {
		t.Errorf("复读目标 = %q, want room-a", reply.GetReceiver().GetUsername())
	}
	if reply.GetType().GetCode() != message.TypeText.Code || reply.GetText().GetContent() != "早上好" {
		t.Errorf("复读消息内容错误: %v", reply)
	}

	if instance.OnConsume(context.Background(), textEvent("room-a", "晚安", messagetype.DirectionInbound)) {
		t.Fatal("不同消息的首次出现不应复读")
	}
	if !instance.OnConsume(context.Background(), textEvent("room-a", "晚安", messagetype.DirectionInbound)) {
		t.Fatal("不同消息再次连续出现时应重新触发复读")
	}
	if len(recorder.sent) != 2 {
		t.Fatalf("出现新消息后发送数 = %d, want 2", len(recorder.sent))
	}
}

func TestOnConsumeKeepsRoomStateSeparate(t *testing.T) {
	recorder := &messageRecorder{}
	instance := &rereadPlugin{Messages: recorder}

	instance.OnConsume(context.Background(), textEvent("room-a", "重复", messagetype.DirectionInbound))
	instance.OnConsume(context.Background(), textEvent("room-b", "重复", messagetype.DirectionInbound))
	if !instance.OnConsume(context.Background(), textEvent("room-a", "重复", messagetype.DirectionInbound)) {
		t.Fatal("room-a 中的重复消息应触发复读")
	}
	if len(recorder.sent) != 1 || recorder.sent[0].GetReceiver().GetUsername() != "room-a" {
		t.Fatalf("复读记录 = %v, want 仅向 room-a 发送", recorder.sent)
	}
}

func TestOnConsumeRepeatsIdenticalEmoji(t *testing.T) {
	recorder := &messageRecorder{}
	instance := &rereadPlugin{Messages: recorder}
	instance.OnConsume(context.Background(), emojiEvent("room-a", &messagetype.Emoji{Desc: "笑哭", ExternMD5: "same"}))
	if !instance.OnConsume(context.Background(), emojiEvent("room-a", &messagetype.Emoji{Desc: "笑哭", ExternMD5: "same"})) {
		t.Fatal("连续相同表情应触发复读")
	}
	if len(recorder.sent) != 1 {
		t.Fatalf("发送消息数 = %d, want 1", len(recorder.sent))
	}

	reply := recorder.sent[0]
	if reply.GetType().GetCode() != message.TypeEmoji.Code || reply.GetEmoji().GetDesc() != "笑哭" {
		t.Fatalf("表情复读内容错误: %v", reply)
	}
}

func TestOnConsumeIgnoresOutboundPrivateAndUnsupportedMessages(t *testing.T) {
	tests := []struct {
		name  string
		event *eventtype.Event
	}{
		{
			name:  "出站群消息",
			event: textEvent("room-a", "你好", messagetype.DirectionOutbound),
		},
		{
			name: "入站私聊",
			event: messageEvent(topic.MessageText, &messagetype.Message{
				Type:      &message.TypeText,
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "alice", Type: contacttype.TypeFriend},
				Content:   "你好",
			}),
		},
		{
			name: "不支持的消息类型",
			event: messageEvent(topic.MessageImage, &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "room-a", Type: contacttype.TypeChatroom},
			}),
		},
		{
			name: "主题与消息类型不一致",
			event: messageEvent(topic.MessageText, &messagetype.Message{
				Type:      &message.TypeEmoji,
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "room-a", Type: contacttype.TypeChatroom},
			}),
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := &messageRecorder{}
			instance := &rereadPlugin{Messages: recorder}
			if instance.OnConsume(context.Background(), testCase.event) {
				t.Fatal("不匹配的消息不应被消费")
			}
			if len(recorder.sent) != 0 {
				t.Fatalf("不匹配消息触发了 %d 次发送", len(recorder.sent))
			}
		})
	}
}

func TestOnConsumeCanRetryAfterSendFailure(t *testing.T) {
	recorder := &messageRecorder{err: errors.New("send failed")}
	instance := &rereadPlugin{Messages: recorder}
	instance.OnConsume(context.Background(), textEvent("room-a", "重试", messagetype.DirectionInbound))
	if instance.OnConsume(context.Background(), textEvent("room-a", "重试", messagetype.DirectionInbound)) {
		t.Fatal("发送失败时不应报告为已消费")
	}

	recorder.err = nil
	if !instance.OnConsume(context.Background(), textEvent("room-a", "重试", messagetype.DirectionInbound)) {
		t.Fatal("发送失败后下一条重复消息应允许重试")
	}
	if len(recorder.sent) != 2 {
		t.Fatalf("发送尝试数 = %d, want 2", len(recorder.sent))
	}
}

func textEvent(room, content string, direction messagetype.Direction) *eventtype.Event {
	return messageEvent(topic.MessageText, &messagetype.Message{
		Type:      &message.TypeText,
		Direction: direction,
		Sender:    &contacttype.Contact{Username: room, Type: contacttype.TypeChatroom},
		Content:   content,
		Data:      &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	})
}

func emojiEvent(room string, emoji *messagetype.Emoji) *eventtype.Event {
	return messageEvent(topic.MessageEmoji, &messagetype.Message{
		Type:      &message.TypeEmoji,
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: room, Type: contacttype.TypeChatroom},
		Data:      &messagetype.Message_Emoji{Emoji: emoji},
	})
}

func messageEvent(topicName string, incoming *messagetype.Message) *eventtype.Event {
	return &eventtype.Event{
		Topic: topicName,
		Data:  &eventtype.Event_Message{Message: incoming},
	}
}
