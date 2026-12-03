package bot

import (
	"testing"

	"github.com/golemwx/plugins/pig/conversation"
)

// TestRevokeAgentMessageScopesOwnership 验证撤回只能操作当前会话的 PiG 消息
func TestRevokeAgentMessageScopesOwnership(t *testing.T) {
	store, err := conversation.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		conversation string
		messageID    uint64
	}{
		{conversation: "room@chatroom", messageID: 21},
		{conversation: "room@chatroom", messageID: 22},
		{conversation: "alice", messageID: 23},
	} {
		if err := store.MarkAgentMessage(item.conversation, item.messageID); err != nil {
			t.Fatal(err)
		}
	}
	sender := &replyMessageRecorder{}
	instance := &pigPlugin{Messages: sender, store: store}

	if err := instance.revokeAgentMessage(t.Context(), "room@chatroom", ""); err != nil {
		t.Fatalf("撤回最近一条消息失败：%v", err)
	}
	if sender.revokedConversation != "room@chatroom" || sender.revokedID != 22 {
		t.Fatalf("默认撤回目标 = (%q, %d)", sender.revokedConversation, sender.revokedID)
	}
	if err := instance.revokeAgentMessage(t.Context(), "room@chatroom", "21"); err != nil || sender.revokedID != 21 {
		t.Fatalf("撤回指定的本会话消息 = %d, %v", sender.revokedID, err)
	}
	if err := instance.revokeAgentMessage(t.Context(), "room@chatroom", "23"); err == nil {
		t.Fatal("不能撤回其他会话中由 PiG 发送的消息")
	}
	if sender.revokeCalls != 2 {
		t.Fatalf("越权撤回仍调用了消息能力：%d 次", sender.revokeCalls)
	}
}
