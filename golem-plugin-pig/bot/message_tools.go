package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
)

// sendAgentMessage 发送消息并记录 PiG 拥有的消息 ID
func (instance *pigPlugin) sendAgentMessage(ctx context.Context, conversation string, outgoing *messagetype.Message) (*messagetype.Receipt, error) {
	if instance.Messages == nil {
		return nil, errors.New("消息发送能力未注入")
	}
	receipt, err := instance.Messages.Send(ctx, outgoing)
	if err != nil {
		return nil, err
	}
	if receipt == nil || receipt.GetID() == 0 {
		return receipt, nil
	}
	instance.mu.RLock()
	store := instance.store
	instance.mu.RUnlock()
	if store != nil {
		if err := store.MarkAgentMessage(conversation, receipt.GetID()); err != nil {
			return receipt, fmt.Errorf("记录 PiG 出站消息: %w", err)
		}
	}
	return receipt, nil
}

// replyQuote 深拷贝入站消息的完整引用元数据
func replyQuote(incoming *messagetype.Message) *messagetype.Message {
	if incoming == nil {
		return nil
	}
	quote := incoming.GetQuote()
	if quote == nil || quote.GetID() == 0 {
		return nil
	}
	cloned, ok := proto.Clone(quote).(*messagetype.Message)
	if !ok {
		return nil
	}
	return cloned
}

// revokeAgentMessage 只撤回 PiG 在当前会话中发出的消息
func (instance *pigPlugin) revokeAgentMessage(ctx context.Context, conversation, rawMessageID string) error {
	if instance.Messages == nil {
		return errors.New("消息发送能力未注入")
	}
	instance.mu.RLock()
	store := instance.store
	instance.mu.RUnlock()
	if store == nil {
		return errors.New("会话存储尚未就绪")
	}
	messageID := store.LastAgentMessage(conversation)
	if strings.TrimSpace(rawMessageID) != "" {
		parsedID, err := strconv.ParseUint(strings.TrimSpace(rawMessageID), 10, 64)
		if err != nil || parsedID == 0 {
			return errors.New("消息编号无效")
		}
		messageID = parsedID
	}
	if messageID == 0 || !store.IsAgentMessage(conversation, messageID) {
		return errors.New("只能撤回当前会话中由 PiG 发送的消息")
	}
	if err := instance.Messages.Revoke(ctx, conversation, messageID); err != nil {
		return err
	}
	return nil
}
