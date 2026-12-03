package main

import (
	"context"
	"testing"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/topic"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// messageRecorder 记录 hello 插件发送的文本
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

// TestOnCapabilityReturnsGreeting 验证 hello 能力的文本格式和准确输出
func TestOnCapabilityReturnsGreeting(test *testing.T) {
	instance := &helloPlugin{}
	result, err := instance.OnCapability(context.Background(), &capabilitytype.Request{
		Name:    "hello",
		Format:  "text/plain",
		Payload: []byte("world"),
	})
	if err != nil {
		test.Fatalf("OnCapability() error = %v", err)
	}
	if result.GetFormat() != "text/plain" || string(result.GetPayload()) != "hello, world from capability" {
		test.Fatalf("OnCapability() result = %+v", result)
	}
}

// TestOnCapabilityRejectsUnsupportedFormat 验证能力拒绝未声明的载荷格式
func TestOnCapabilityRejectsUnsupportedFormat(test *testing.T) {
	instance := &helloPlugin{}
	_, err := instance.OnCapability(context.Background(), &capabilitytype.Request{Format: "application/json"})
	if status.Code(err) != codes.InvalidArgument {
		test.Fatalf("OnCapability() code = %s, want %s", status.Code(err), codes.InvalidArgument)
	}
}

// TestOnConsumeRepliesToOrdinaryText 验证普通入站文本会收到消息回复
func TestOnConsumeRepliesToOrdinaryText(test *testing.T) {
	sender := &messageRecorder{}
	instance := &helloPlugin{Messages: sender}
	event := &eventtype.Event{
		Topic: topic.MessageText,
		Data: &eventtype.Event_Message{Message: &messagetype.Message{
			Direction: messagetype.DirectionInbound,
			Sender:    &contacttype.Contact{Username: "alice"},
			Content:   "world",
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
	if reply.GetType().GetCode() != message.TypeText.Code || reply.GetText().GetContent() != "hello, world from message" {
		test.Fatalf("回复正文无效: %v", reply)
	}
}
