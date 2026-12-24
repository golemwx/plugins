package bot

import (
	"context"
	"reflect"
	"testing"

	"github.com/golemwx/plugins/pig/conversation"
	"github.com/golemwx/sdk/business/message"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
)

type replyMessageRecorder struct {
	sent                []*messagetype.Message // 已发送的消息
	receiptID           uint64                 // 模拟发送回执 ID
	revokedConversation string                 // 最近一次撤回会话
	revokedID           uint64                 // 最近一次撤回消息 ID
	revokeCalls         int                    // 撤回调用次数
}

func (recorder *replyMessageRecorder) Send(_ context.Context, outgoing *messagetype.Message) (*messagetype.Receipt, error) {
	recorder.sent = append(recorder.sent, outgoing)
	if recorder.receiptID == 0 {
		return nil, nil
	}
	return &messagetype.Receipt{ID: recorder.receiptID}, nil
}

func (recorder *replyMessageRecorder) Revoke(_ context.Context, conversation string, messageID uint64) error {
	recorder.revokedConversation = conversation
	recorder.revokedID = messageID
	recorder.revokeCalls++
	return nil
}

var _ message.Ability = (*replyMessageRecorder)(nil)

// TestSplitReplyMessagesRemovesBlankLines 验证回复最多拆成两条且不会保留空行。
func TestSplitReplyMessagesRemovesBlankLines(t *testing.T) {
	tests := []struct {
		name  string
		reply string
		want  []string
	}{
		{name: "single bubble", reply: "  你好呀  ", want: []string{"你好呀"}},
		{name: "two bubbles", reply: "刚看到消息\n我来看看", want: []string{"刚看到消息", "我来看看"}},
		{name: "blank lines and extra paragraphs", reply: "第一句\r\n\r\n第二句\n\n第三句", want: []string{"第一句", "第二句 第三句"}},
		{name: "empty reply", reply: " \n\n ", want: []string{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := splitReplyMessages(test.reply); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("splitReplyMessages(%q) = %#v, want %#v", test.reply, got, test.want)
			}
		})
	}
}

func TestSendAgentReplySuppressesNoReplyForEveryConversation(t *testing.T) {
	for _, conversation := range []string{"alice", "room@chatroom"} {
		t.Run(conversation, func(t *testing.T) {
			recorder := &replyMessageRecorder{}
			instance := &pigPlugin{Messages: recorder}
			if err := instance.sendAgentReply(t.Context(), conversation, "  NO_REPLY\n", nil); err != nil {
				t.Fatalf("sendAgentReply() error = %v", err)
			}
			if len(recorder.sent) != 0 {
				t.Fatalf("NO_REPLY sent %d outbound messages", len(recorder.sent))
			}
		})
	}
}

// TestSendAgentReplyQuotesIncomingMessage 验证普通文本回复保留完整引用元数据
func TestSendAgentReplyQuotesIncomingMessage(t *testing.T) {
	store, err := conversation.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	quote := fullQuoteFixture()
	incoming := &messagetype.Message{Quote: quote}
	sender := &replyMessageRecorder{receiptID: 123}
	instance := &pigPlugin{Messages: sender, store: store}
	if err := instance.sendAgentReply(t.Context(), "room@chatroom", "这张图看起来不错", replyQuote(incoming)); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].GetType().GetDesc() != message.TypeQuote.Desc ||
		sender.sent[0].GetQuote() == nil || sender.sent[0].GetQuote() == quote ||
		!proto.Equal(sender.sent[0].GetQuote(), quote) {
		t.Fatalf("引用回复载荷不符：%v", sender.sent)
	}
	if store.LastAgentMessage("room@chatroom") != 123 {
		t.Fatal("文本回复回执未记录为 PiG 消息")
	}
}
