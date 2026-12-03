package main

import (
	"context"
	"testing"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/topic"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
)

// messageRecorder 记录插件发出的文本回复
type messageRecorder struct {
	sent []*messagetype.Message // 已发送的消息
}

// Send 保存发送消息并返回空回执
func (recorder *messageRecorder) Send(_ context.Context, value *messagetype.Message) (*messagetype.Receipt, error) {
	recorder.sent = append(recorder.sent, value)
	return &messagetype.Receipt{}, nil
}

// Revoke 为消息能力测试实现撤回入口
func (recorder *messageRecorder) Revoke(context.Context, string, uint64) error {
	return nil
}

// TestConversationTargetUsesMessageDirection 验证入站和出站消息取正确会话目标
func TestConversationTargetUsesMessageDirection(test *testing.T) {
	tests := []struct {
		name    string               // 场景名称
		message *messagetype.Message // 来源消息
		want    string               // 预期会话目标
	}{
		{
			name: "入站消息使用发送者",
			message: &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "alice"},
			},
			want: "alice",
		},
		{
			name: "出站消息使用接收者",
			message: &messagetype.Message{
				Direction: messagetype.DirectionOutbound,
				Receiver:  &contacttype.Contact{Username: "room@chatroom"},
			},
			want: "room@chatroom",
		},
		{name: "空消息无目标"},
	}

	for _, testCase := range tests {
		test.Run(testCase.name, func(t *testing.T) {
			if got := conversationTarget(testCase.message); got != testCase.want {
				t.Fatalf("conversationTarget() = %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestOnConsumeRepliesToInboundText 验证消费者回复来源会话并确认消费
func TestOnConsumeRepliesToInboundText(test *testing.T) {
	sender := &messageRecorder{}
	instance := &instancePlugin{Messages: sender}
	event := &eventtype.Event{
		Topic: topic.MessageText,
		Data: &eventtype.Event_Message{Message: &messagetype.Message{
			Direction: messagetype.DirectionInbound,
			Sender:    &contacttype.Contact{Username: "alice"},
			Content:   "你好",
		}},
	}

	if !instance.OnConsume(context.Background(), event) {
		test.Fatal("OnConsume() = false, want true")
	}
	if len(sender.sent) != 1 {
		test.Fatalf("发送消息数 = %d, want 1", len(sender.sent))
	}
	reply := sender.sent[0]
	if reply.GetReceiver().GetUsername() != "alice" {
		test.Fatalf("回复目标 = %q, want alice", reply.GetReceiver().GetUsername())
	}
	if reply.GetType().GetCode() != message.TypeText.Code || reply.GetText().GetContent() != "example received: 你好" {
		test.Fatalf("回复正文无效: %v", reply)
	}
}

// TestOnConsumeIgnoresOutboundMessages 验证出站文本不会被消费者重复回复
func TestOnConsumeIgnoresOutboundMessages(test *testing.T) {
	sender := &messageRecorder{}
	instance := &instancePlugin{Messages: sender}
	event := &eventtype.Event{
		Topic: topic.MessageText,
		Data: &eventtype.Event_Message{Message: &messagetype.Message{
			Direction: messagetype.DirectionOutbound,
			Receiver:  &contacttype.Contact{Username: "alice"},
			Content:   "outbound",
		}},
	}

	if instance.OnConsume(context.Background(), event) {
		test.Fatal("出站消息不应报告为已消费")
	}
	if len(sender.sent) != 0 {
		test.Fatalf("出站消息触发了 %d 条回复, want 0", len(sender.sent))
	}
}
