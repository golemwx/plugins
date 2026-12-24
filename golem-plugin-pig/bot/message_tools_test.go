package bot

import (
	"testing"
	"time"

	"github.com/golemwx/plugins/pig/conversation"
	chatroomtype "github.com/golemwx/sdk/types/chatroom"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fullQuoteFixture 构造包含完整原消息元数据的引用测试载荷
func fullQuoteFixture() *messagetype.Message {
	return &messagetype.Message{
		ID:        82,
		Type:      &messagetype.Type{Code: 1, Desc: "文本"},
		Sender:    &contacttype.Contact{Username: "room@chatroom", Nickname: "会话昵称"},
		Member:    &chatroomtype.Member{Chatroom: "room@chatroom", Username: "member-bob", Nickname: "成员昵称", DisplayName: "群内昵称"},
		Content:   "原消息内容",
		Raw:       "<msg><appmsg><title>原消息内容</title></appmsg></msg>",
		Timestamp: timestamppb.New(time.Unix(1700000000, 123456789)),
		Data:      &messagetype.Message_Text{Text: &messagetype.Text{Content: "原消息内容"}},
	}
}

// TestReplyQuoteClonesFullMetadata 验证引用回复深拷贝完整原消息资料且不共享嵌套指针
func TestReplyQuoteClonesFullMetadata(t *testing.T) {
	quote := fullQuoteFixture()
	incoming := &messagetype.Message{Quote: quote}
	cloned := replyQuote(incoming)
	if cloned == nil || cloned == quote || !proto.Equal(cloned, quote) {
		t.Fatalf("replyQuote() 未完整复制引用：%v", cloned)
	}
	if cloned.GetSender() == quote.GetSender() || cloned.GetMember() == quote.GetMember() ||
		cloned.GetType() == quote.GetType() || cloned.GetTimestamp() == quote.GetTimestamp() ||
		cloned.GetText() == quote.GetText() {
		t.Fatal("replyQuote() 返回了共享的嵌套引用指针")
	}
	before := proto.Clone(quote).(*messagetype.Message)
	cloned.ID = 1
	cloned.Type.Desc = "已修改"
	cloned.Sender.Username = "changed"
	cloned.Member.Username = "changed"
	cloned.Content = "已修改"
	cloned.Timestamp.Seconds = 1
	cloned.GetText().Content = "已修改"
	if !proto.Equal(quote, before) {
		t.Fatal("修改返回引用后污染了入站消息")
	}
}

// TestReplyQuoteRejectsMissingOrZeroTarget 验证无引用或无目标 ID 时不生成引用
func TestReplyQuoteRejectsMissingOrZeroTarget(t *testing.T) {
	if got := replyQuote(nil); got != nil {
		t.Fatalf("replyQuote(nil) = %v", got)
	}
	if got := replyQuote(&messagetype.Message{}); got != nil {
		t.Fatalf("replyQuote(without quote) = %v", got)
	}
	if got := replyQuote(&messagetype.Message{Quote: &messagetype.Message{Content: "无编号"}}); got != nil {
		t.Fatalf("replyQuote(zero id) = %v", got)
	}
}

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
