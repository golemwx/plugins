package bot

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MichaelKinsy/PiG/ai"
	"github.com/golemwx/plugins/pig/emoji"
	"github.com/golemwx/plugins/pig/policy"
	"github.com/golemwx/sdk/business/contact"
	messagebusiness "github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/frame"
	"github.com/golemwx/sdk/plugin"
	chatroomtype "github.com/golemwx/sdk/types/chatroom"
	commandtype "github.com/golemwx/sdk/types/command"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// stickerMD5 是测试消息携带的微信表情标识
const stickerMD5 = "0123456789abcdef0123456789abcdef"

// ownerLookup 提供测试中的宿主绑定状态
type ownerLookup struct {
	contact.Ability                      // 仅使用 GetOwner
	owner           *contacttype.Contact // 当前绑定的管理员
	err             error                // 宿主查询结果
}

// GetOwner 返回测试管理员，不按昵称匹配
func (lookup ownerLookup) GetOwner(context.Context) (*contacttype.Contact, error) {
	return lookup.owner, lookup.err
}

type stickerTransport func(*http.Request) (*http.Response, error)

// RoundTrip 记录测试中的 CDN 请求
func (transport stickerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

// TestEmojiCollectionSources 验证来源授权由插件检查而非模型自行判断
func TestEmojiCollectionSources(t *testing.T) {
	library, err := emoji.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = library.Close() })
	for _, test := range []struct {
		name, scope, sender                    string
		group, outbound, unknownOwner, allowed bool
	}{
		{name: "旧配置只接收管理员私聊", sender: "owner", allowed: true},
		{name: "昵称相同也不是管理员", scope: "owner_private", sender: "other"},
		{name: "管理员在群里不是私聊", scope: "owner_private", sender: "owner", group: true},
		{name: "未绑定管理员", sender: "owner", unknownOwner: true},
		{name: "所有私聊不依赖管理员绑定", scope: "private", sender: "other", unknownOwner: true, allowed: true},
		{name: "私聊模式排除群", scope: "private", sender: "other", group: true},
		{name: "显式开放群来源", scope: "all", sender: "other", group: true, allowed: true},
		{name: "出站永不收藏", scope: "all", sender: "other", outbound: true},
		{name: "关闭后排除管理员", scope: "off", sender: "owner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			contacts := ownerLookup{owner: &contacttype.Contact{Username: "owner"}}
			if test.unknownOwner {
				contacts.err = errors.New("未绑定")
			}
			instance := &pigPlugin{emojis: library, Contacts: contacts, Settings: &plugin.Config[policy.Config]{Snapshot: policy.Config{EmojiCollection: test.scope}}}
			msg := &messagetype.Message{
				Direction: messagetype.DirectionInbound, Sender: &contacttype.Contact{Username: test.sender, Nickname: "owner"},
				Data: &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{Media: &messagetype.Media{MD5: stickerMD5}}},
			}
			if test.group {
				msg.Member = &chatroomtype.Member{Chatroom: "room@chatroom", Username: test.sender}
			}
			if test.outbound {
				msg.Direction, msg.Receiver = messagetype.DirectionOutbound, msg.Sender
			}
			conversation, _ := conversationFor(msg)
			current := &mediaTaskContext{message: msg, conversation: conversation, viewedEmojis: map[string]struct{}{"1": {}}}
			_, err := instance.saveIncomingEmoji(t.Context(), current, "1", "开心", "庆祝", "恭喜")
			if (err == nil) != test.allowed {
				t.Fatalf("收藏结果 = %v，允许 = %t", err, test.allowed)
			}
		})
	}
}

// TestEmojiReadCollectAndSend 验证只为读图下载一次、收藏和发送均不取原图
func TestEmojiReadCollectAndSend(t *testing.T) {
	const imageData = "GIF89a-image"
	downloads := 0
	client := &http.Client{Transport: stickerTransport(func(request *http.Request) (*http.Response, error) {
		downloads++
		if request.Method != http.MethodGet || request.URL.RawQuery != "id=1&format=gif" {
			t.Fatalf("表情 CDN 请求不符：%v", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(imageData)), Request: request}, nil
	})}
	library, err := emoji.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = library.Close() })
	sender := &reminderMessageRecorder{}
	instance := &pigPlugin{emojis: library, emojiHTTPClient: client, Messages: sender,
		Settings: &plugin.Config[policy.Config]{Snapshot: policy.Default()}, Contacts: ownerLookup{owner: &contacttype.Contact{Username: "alice"}}}
	current := &mediaTaskContext{conversation: "alice", message: &messagetype.Message{
		Direction: messagetype.DirectionInbound, Sender: &contacttype.Contact{Username: "alice"}, Content: "看看这个",
		Quote: &messagetype.Message{ID: 42, Sender: &contacttype.Contact{Username: "bob"},
			Data: &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{ExternMD5: strings.ToUpper(stickerMD5),
				Media: &messagetype.Media{FileID: "https://emoji.example/file?id=1&format=gif", MD5: "invalid"}}}},
	}}
	if _, err := instance.saveIncomingEmoji(t.Context(), current, "1", "笑", "开心", "庆祝"); err == nil {
		t.Fatal("未读过的表情不应入库")
	}
	result, err := instance.readIncomingMedia(t.Context(), current, "1")
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("读图失败：%v, %v", result, err)
	}
	image, ok := result.Content[1].(ai.ImageContent)
	if !ok || image.MimeType != "image/gif" || image.Data != base64.StdEncoding.EncodeToString([]byte(imageData)) {
		t.Fatalf("模型未获得原图：%v", result.Content[1])
	}
	if label, ok := result.Content[0].(ai.TextContent); !ok || !strings.Contains(label.Text, "可收藏") {
		t.Fatalf("未提示允许分析新表情：%v", result.Content[0])
	}
	entry, err := instance.saveIncomingEmoji(t.Context(), current, "1", "笑", "开心", "庆祝")
	if err != nil || entry.ID != stickerMD5 {
		t.Fatalf("收藏结果：%v, %v", entry, err)
	}
	reference, _ := findMediaReference(current.message, "1")
	if instance.shouldSuggestEmojiCollection(t.Context(), current, reference) {
		t.Fatal("已有分析的表情不应再次要求标注")
	}
	if _, err := instance.sendSavedEmoji(t.Context(), "room@chatroom", entry.ID, nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || downloads != 1 {
		t.Fatalf("发送 %d 次，下载 %d 次", len(sender.sent), downloads)
	}
	sent := sender.sent[0]
	if sent.GetReceiver().GetUsername() != "room@chatroom" || sent.GetEmoji().GetMedia().GetMD5() != stickerMD5 || sent.GetEmoji().GetMedia().GetFileID() != "" {
		t.Fatalf("发往原会话的原生表情不符：%v", sent)
	}
}

// TestForwardEmojiWithOnlyMD5 验证未收藏且没有 CDN 信息的当前表情仍可直接转发
func TestForwardEmojiWithOnlyMD5(t *testing.T) {
	sender := &reminderMessageRecorder{}
	instance := &pigPlugin{Messages: sender}
	quote := fullQuoteFixture()
	quote.ID = 100
	quote.Data = &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{ExternMD5: stickerMD5}}
	current := &mediaTaskContext{conversation: "room@chatroom", message: &messagetype.Message{Quote: quote}}
	if _, err := instance.forwardIncomingMedia(t.Context(), current, "1"); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].GetType().GetCode() != messagebusiness.TypeEmoji.Code ||
		sender.sent[0].GetEmoji().GetMedia().GetMD5() != stickerMD5 {
		t.Fatal("仅凭消息自带的 MD5 直接转发表情失败")
	}
	if sender.sent[0].GetQuote() == nil || sender.sent[0].GetQuote() == quote ||
		!proto.Equal(sender.sent[0].GetQuote(), quote) {
		t.Fatalf("表情引用元数据丢失：%v", sender.sent[0].GetQuote())
	}
}

// TestEmojiPolicyCommand 验证 SDK 可解析省略参数的查询且拒绝非管理员
func TestEmojiPolicyCommand(t *testing.T) {
	sender := &reminderMessageRecorder{}
	instance := &pigPlugin{Messages: sender, Settings: &plugin.Config[policy.Config]{Snapshot: policy.Default()}}
	commands, err := frame.NewCommandSet(instance.Commands())
	if err != nil {
		t.Fatal(err)
	}
	invocation := &commandtype.Invocation{Raw: "/pig policy emoji", Owner: true, Message: &messagetype.Message{Sender: &contacttype.Contact{Username: "alice"}}}
	notice, err := commands.Run(t.Context(), invocation, instance)
	if err != nil || notice != "" || len(sender.sent) != 1 || !strings.Contains(sender.sent[0].GetText().GetContent(), "owner_private") {
		t.Fatalf("默认策略查询失败：%v, %q, %v", err, notice, sender.sent)
	}
	invocation.Owner, invocation.Raw = false, "/pig policy emoji all"
	if _, err := commands.Run(t.Context(), invocation, instance); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("普通用户修改表情范围：%v", err)
	}
}
