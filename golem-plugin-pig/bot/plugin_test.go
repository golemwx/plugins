package bot

import (
	"math"
	"strings"
	"testing"

	"github.com/MichaelKinsy/PiG/agent"
	"github.com/MichaelKinsy/PiG/ai"
	pigpolicy "github.com/golemwx/plugins/pig/policy"
	"github.com/golemwx/sdk/plugin"
	chatroomtype "github.com/golemwx/sdk/types/chatroom"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
)

// TestSelectProbability 验证概率策略的边界值
func TestSelectProbability(t *testing.T) {
	tests := []struct {
		name        string
		probability int
		want        bool
	}{
		{name: "zero never selects", probability: 0, want: false},
		{name: "negative never selects", probability: -1, want: false},
		{name: "one hundred always selects", probability: 100, want: true},
		{name: "above one hundred always selects", probability: 101, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := pigpolicy.SelectProbability(test.probability); got != test.want {
				t.Fatalf("SelectProbability(%d) = %t, want %t", test.probability, got, test.want)
			}
		})
	}
}

// TestAssistantReplyText 仅接受当前轮正常结束的助手文本
func TestAssistantReplyText(t *testing.T) {
	messages := []agent.AgentMessage{
		{Assistant: &agent.AssistantMessage{
			Content:    []ai.AssistantContentBlock{ai.TextContent{Text: "失败的部分内容"}},
			StopReason: ai.StopReasonError,
		}},
		{Assistant: &agent.AssistantMessage{
			Content:    []ai.AssistantContentBlock{ai.TextContent{Text: "  正常回复  "}},
			StopReason: ai.StopReasonStop,
		}},
	}
	if got := assistantReplyText(messages); got != "正常回复" {
		t.Fatalf("assistantReplyText() = %q, want %q", got, "正常回复")
	}
	if got := assistantReplyText(messages[:1]); got != "" {
		t.Fatalf("assistantReplyText(failed turn) = %q, want empty", got)
	}
}

func TestIsNoReply(t *testing.T) {
	tests := []struct {
		name  string
		reply string
		want  bool
	}{
		{name: "exact marker", reply: "NO_REPLY", want: true},
		{name: "trimmed marker", reply: "  NO_REPLY\n", want: true},
		{name: "case insensitive", reply: "no_reply", want: true},
		{name: "normal reply", reply: "我在", want: false},
		{name: "marker in sentence", reply: "NO_REPLY 我在", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isNoReply(test.reply); got != test.want {
				t.Fatalf("isNoReply(%q) = %t, want %t", test.reply, got, test.want)
			}
		})
	}
}

func TestPromptForMessageDescribesMediaInsteadOfHashOrPlaceholder(t *testing.T) {
	tests := []struct {
		name    string
		message *messagetype.Message
		want    string
		avoid   string
	}{
		{
			name: "emoji hash",
			message: &messagetype.Message{
				Content: "29188ac4b23fc60254c924e1dd858831",
				Data: &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{
					Desc:  "开心",
					Media: &messagetype.Media{FileID: "file-1", AesKey: "secret", Size: 128},
				}},
			},
			want:  "收到一个微信表情包。表情描述：开心",
			avoid: "29188ac4b23fc60254c924e1dd858831",
		},
		{
			name: "image dimensions placeholder",
			message: &messagetype.Message{
				Content: "[0 x 0] 1 MB",
				Data: &messagetype.Message_Image{Image: &messagetype.Image{
					Media: &messagetype.Media{FileID: "file-2", AesKey: "secret", Size: 128},
				}},
			},
			want:  "收到一张图片。",
			avoid: "[0 x 0]",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			prompt := promptForMessage(test.message)
			if !strings.Contains(prompt, test.want) || strings.Contains(prompt, test.avoid) || strings.Contains(prompt, "secret") {
				t.Fatalf("promptForMessage() = %q, want %q without %q or CDN secrets", prompt, test.want, test.avoid)
			}
		})
	}
}

// TestPromptForQuotedImageIncludesScopedAttachment 验证引用图片摘要和附件编号不会暴露 CDN 凭据
func TestPromptForQuotedImageIncludesScopedAttachment(t *testing.T) {
	incoming := &messagetype.Message{
		Data: &messagetype.Message_Text{Text: &messagetype.Text{Content: "这张图是什么"}},
		Quote: &messagetype.Message{
			ID: 82, Type: &messagetype.Type{Desc: "图片"}, Sender: &contacttype.Contact{Nickname: "张三"},
			Data: &messagetype.Message_Image{Image: &messagetype.Image{
				Media: &messagetype.Media{FileID: "private-cdn-id", AesKey: "private-aes-key"},
			}},
		},
	}
	prompt := promptForMessage(incoming)
	for _, expected := range []string{"这张图是什么", "被引用消息", "消息编号 82", "1: image（来自引用消息）"} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("prompt 未包含 %q：%s", expected, prompt)
		}
	}
	if strings.Contains(prompt, "private-cdn-id") || strings.Contains(prompt, "private-aes-key") {
		t.Fatalf("prompt 暴露了引用媒体凭据：%s", prompt)
	}
}

// TestMessageBodySummaryCoversCommonTypes 验证常见消息类型生成可读正文
func TestMessageBodySummaryCoversCommonTypes(t *testing.T) {
	tests := []struct {
		name    string
		message *messagetype.Message
		want    string
	}{
		{
			name: "voice transcript",
			message: &messagetype.Message{Data: &messagetype.Message_Voice{Voice: &messagetype.Voice{
				Content: stringPointer("晚上十点提醒我"),
			}}},
			want: "语音识别文本：晚上十点提醒我",
		},
		{
			name:    "video without body",
			message: &messagetype.Message{Data: &messagetype.Message_Video{Video: &messagetype.Video{}}},
			want:    "收到一段视频。",
		},
		{
			name: "file without body",
			message: &messagetype.Message{Data: &messagetype.Message_File{File: &messagetype.File{
				Name: stringPointer("agenda.docx"),
			}}},
			want: "收到一个文件：agenda.docx",
		},
		{
			name: "link card",
			message: &messagetype.Message{Data: &messagetype.Message_Link{Link: &messagetype.Link{
				Title: "活动详情", Desc: "周末见", URL: "https://example.test/event",
			}}},
			want: "收到一个链接：活动详情。周末见。https://example.test/event",
		},
		{
			name: "contact card",
			message: &messagetype.Message{Data: &messagetype.Message_NameCard{NameCard: &messagetype.NameCard{
				Nickname: "小林", Username: "private-user-id",
			}}},
			want: "收到一张联系人名片：小林",
		},
		{
			name: "location",
			message: &messagetype.Message{Data: &messagetype.Message_Position{Position: &messagetype.Position{
				Name: "西湖公园", Lat: 30.2, Lon: 120.1,
			}}},
			want: "收到一个位置：西湖公园",
		},
		{
			name: "mini program",
			message: &messagetype.Message{Data: &messagetype.Message_MiniProgram{MiniProgram: &messagetype.MiniProgram{
				Title: "天气预报", AppID: "private-app-id", URL: "https://example.test/secret",
			}}},
			want: "收到一个小程序分享：天气预报",
		},
		{
			name:    "payment card",
			message: &messagetype.Message{Data: &messagetype.Message_RedPacket{RedPacket: &messagetype.RedPacket{PayMessageID: "private-payment-id"}}},
			want:    "收到一条红包消息。",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := messageBodySummary(test.message)
			if got != test.want {
				t.Fatalf("messageBodySummary() = %q, want %q", got, test.want)
			}
			if strings.Contains(got, "private-user-id") || strings.Contains(got, "private-app-id") ||
				strings.Contains(got, "private-payment-id") || strings.Contains(got, "secret") {
				t.Fatalf("私有标识不应进入模型提示：%q", got)
			}
		})
	}
}

// stringPointer 为消息测试构造可选字符串字段
func stringPointer(value string) *string { return &value }

// TestConversationFor 验证私聊和群聊会话标识
func TestConversationFor(t *testing.T) {
	tests := []struct {
		name         string
		message      *messagetype.Message
		conversation string
		isGroup      bool
	}{
		{
			name: "private inbound",
			message: &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "alice"},
			},
			conversation: "alice",
		},
		{
			name: "group member message",
			message: &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Member:    &chatroomtype.Member{Chatroom: "room@chatroom"},
			},
			conversation: "room@chatroom",
			isGroup:      true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotConversation, gotGroup := conversationFor(test.message)
			if gotConversation != test.conversation || gotGroup != test.isGroup {
				t.Fatalf("conversationFor() = (%q, %t), want (%q, %t)", gotConversation, gotGroup, test.conversation, test.isGroup)
			}
		})
	}
}

// TestPigPluginMetadataAndSubscriptions 验证最后执行的 Consumer 和消息订阅
func TestPigPluginMetadataAndSubscriptions(t *testing.T) {
	instance := &pigPlugin{}
	metadata := instance.Metadata()
	if metadata.GetPriority() != math.MaxInt32 || metadata.GetNext() {
		t.Fatalf("Metadata() priority/next = %d/%t", metadata.GetPriority(), metadata.GetNext())
	}
	subscriptions := instance.Subscriptions()
	if len(subscriptions) != 2 || subscriptions[0].GetMode() != plugintype.SubscribeModeObserver || subscriptions[1].GetMode() != plugintype.SubscribeModeConsumer {
		t.Fatalf("Subscriptions() = %+v, want mutual observer and inbound consumer", subscriptions)
	}
}

// TestPigPluginOnConsumeQueuesCopy 验证 Consumer 入队且不共享原消息指针
func TestPigPluginOnConsumeQueuesCopy(t *testing.T) {
	queue := make(chan messageTask, 1)
	instance := &pigPlugin{
		Settings:      &plugin.Config[pigpolicy.Config]{Snapshot: pigpolicy.Default()},
		queue:         queue,
		workerContext: t.Context(),
	}
	incoming := &messagetype.Message{
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: "alice"},
		Content:   "hello",
	}
	if !instance.OnConsume(t.Context(), &eventtype.Event{ID: "event-1", Data: &eventtype.Event_Message{Message: incoming}}) {
		t.Fatal("OnConsume() rejected an enabled private message")
	}
	incoming.Content = "mutated"
	task := <-queue
	if task.message.GetContent() != "hello" || task.eventID != "event-1" {
		t.Fatalf("queued task = %+v, want independent message copy", task)
	}
}

// TestPigPluginOnConsumeRejectsFullQueue 验证队列满时不接管消息
func TestPigPluginOnConsumeRejectsFullQueue(t *testing.T) {
	queue := make(chan messageTask, 1)
	queue <- messageTask{}
	instance := &pigPlugin{
		Settings:      &plugin.Config[pigpolicy.Config]{Snapshot: pigpolicy.Default()},
		queue:         queue,
		workerContext: t.Context(),
	}
	incoming := &messagetype.Message{
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: "alice"},
		Content:   "hello",
	}
	if instance.OnConsume(t.Context(), &eventtype.Event{ID: "event-2", Data: &eventtype.Event_Message{Message: incoming}}) {
		t.Fatal("OnConsume() accepted a message while the queue was full")
	}
}

// TestPigPluginOnConsumeQueuesBotMentionAtZeroProbability 验证零概率群聊中的机器人提及仍会入队
func TestPigPluginOnConsumeQueuesBotMentionAtZeroProbability(t *testing.T) {
	queue := make(chan messageTask, 1)
	instance := &pigPlugin{
		Settings:      &plugin.Config[pigpolicy.Config]{Snapshot: pigpolicy.Default()},
		queue:         queue,
		workerContext: t.Context(),
	}
	incoming := &messagetype.Message{
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: "room@chatroom"},
		Receiver:  &contacttype.Contact{Username: "bot-account"},
		Content:   "@机器人 在吗",
		Data: &messagetype.Message_Text{Text: &messagetype.Text{
			Content: "@机器人 在吗", Reminds: []string{"bot-account"},
		}},
	}
	if !instance.OnConsume(t.Context(), &eventtype.Event{ID: "event-mention", Data: &eventtype.Event_Message{Message: incoming}}) {
		t.Fatal("OnConsume() rejected a structured bot mention at zero group probability")
	}
	task := <-queue
	if !task.isGroup || !task.mentioned || task.probabilitySelected {
		t.Fatalf("queued mention task = %+v, want a group mention exempt from probability", task)
	}
}

// TestPigPluginOnConsumeTreatsOnlyBotPatAsMention 验证只把拍到机器人的群消息视为点名必回
func TestPigPluginOnConsumeTreatsOnlyBotPatAsMention(t *testing.T) {
	for _, test := range []struct {
		name       string
		pattedUser string
		wantQueued bool
	}{
		{name: "bot", pattedUser: "bot-account", wantQueued: true},
		{name: "another member", pattedUser: "alice", wantQueued: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			queue := make(chan messageTask, 1)
			instance := &pigPlugin{
				Settings:      &plugin.Config[pigpolicy.Config]{Snapshot: pigpolicy.Default()},
				queue:         queue,
				workerContext: t.Context(),
			}
			incoming := &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "alice"},
				Receiver:  &contacttype.Contact{Username: "bot-account"},
				Data: &messagetype.Message_Pat{Pat: &messagetype.Pat{
					Conversation: "room@chatroom", From: "alice", To: test.pattedUser,
				}},
			}
			accepted := instance.OnConsume(t.Context(), &eventtype.Event{
				ID: "event-pat-" + test.name, Data: &eventtype.Event_Message{Message: incoming},
			})
			if accepted != test.wantQueued {
				t.Fatalf("OnConsume() = %t, want %t", accepted, test.wantQueued)
			}
			if !accepted {
				return
			}
			task := <-queue
			if !task.isGroup || !task.mentioned || task.probabilitySelected {
				t.Fatalf("queued pat task = %+v, want a group mention exempt from probability", task)
			}
		})
	}
}

// TestPigPluginOnConsumeTreatsOnlyQuotedBotMessageAsMention 验证群聊引用机器人消息必回但引用其他人不绕过概率
func TestPigPluginOnConsumeTreatsOnlyQuotedBotMessageAsMention(t *testing.T) {
	for _, test := range []struct {
		name         string
		quotedSender string
		quotedMember string
		wantQueued   bool
	}{
		{name: "群聊引用机器人消息", quotedSender: "room@chatroom", quotedMember: "bot-account", wantQueued: true},
		{name: "群聊引用其他成员消息", quotedSender: "room@chatroom", quotedMember: "bob", wantQueued: false},
		{name: "群聊缺少成员时回退发送者", quotedSender: "bot-account", wantQueued: true},
		{name: "群聊优先成员而非发送者", quotedSender: "bot-account", quotedMember: "bob", wantQueued: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			queue := make(chan messageTask, 1)
			instance := &pigPlugin{
				Settings:      &plugin.Config[pigpolicy.Config]{Snapshot: pigpolicy.Default()},
				queue:         queue,
				workerContext: t.Context(),
			}
			quote := &messagetype.Message{
				ID: 42, Sender: &contacttype.Contact{Username: test.quotedSender},
			}
			if test.quotedMember != "" {
				quote.Member = &chatroomtype.Member{Chatroom: "room@chatroom", Username: test.quotedMember}
			}
			incoming := &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "room@chatroom"},
				Receiver:  &contacttype.Contact{Username: "bot-account"},
				Content:   "帮我看看这个",
				Data:      &messagetype.Message_Text{Text: &messagetype.Text{Content: "帮我看看这个"}},
				Quote:     quote,
			}
			accepted := instance.OnConsume(t.Context(), &eventtype.Event{
				ID: "event-quote-" + test.name, Data: &eventtype.Event_Message{Message: incoming},
			})
			if accepted != test.wantQueued {
				t.Fatalf("OnConsume() = %t, want %t", accepted, test.wantQueued)
			}
			if !accepted {
				return
			}
			task := <-queue
			if !task.isGroup || !task.mentioned || task.probabilitySelected {
				t.Fatalf("queued quote task = %+v, want a group mention exempt from probability", task)
			}
		})
	}
}

// TestIsQuotedBotSelectsMemberThenSender 验证群聊优先引用成员、单聊回退引用发送者
func TestIsQuotedBotSelectsMemberThenSender(t *testing.T) {
	instance := &pigPlugin{selfUsername: "bot-account"}
	matchesBot := func(target string) bool { return target == "bot-account" }
	tests := []struct {
		name   string
		quoted *messagetype.Message
		want   bool
	}{
		{
			name: "群聊引用机器人消息",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "room@chatroom"},
				Member: &chatroomtype.Member{Chatroom: "room@chatroom", Username: "bot-account"},
			},
			want: true,
		},
		{
			name: "群聊引用其他成员",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "room@chatroom"},
				Member: &chatroomtype.Member{Chatroom: "room@chatroom", Username: "bob"},
			},
		},
		{
			name: "群聊缺少成员时回退发送者",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "bot-account"},
			},
			want: true,
		},
		{
			name: "群聊成员优先于发送者",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "bot-account"},
				Member: &chatroomtype.Member{Chatroom: "room@chatroom", Username: "bob"},
			},
		},
		{
			name: "单聊引用机器人消息",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "bot-account"},
			},
			want: true,
		},
		{
			name: "单聊引用对方消息",
			quoted: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "alice"},
			},
		},
		{name: "没有引用", quoted: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := instance.isQuotedBot(test.quoted, matchesBot); got != test.want {
				t.Fatalf("isQuotedBot() = %t, want %t", got, test.want)
			}
		})
	}
}

// TestQuotedMessageSummaryPrefersMemberThenSender 验证引用摘要优先成员资料再回退发送者
func TestQuotedMessageSummaryPrefersMemberThenSender(t *testing.T) {
	tests := []struct {
		name   string
		quoted *messagetype.Message
		want   string
		avoid  string
	}{
		{
			name: "群聊成员群昵称",
			quoted: &messagetype.Message{
				ID: 82, Type: &messagetype.Type{Desc: "文本"}, Content: "原消息",
				Sender: &contacttype.Contact{Username: "room@chatroom", Nickname: "会话昵称"},
				Member: &chatroomtype.Member{Username: "member-bob", Nickname: "成员昵称", DisplayName: "群内昵称"},
			},
			want:  "发送者 群内昵称",
			avoid: "会话昵称",
		},
		{
			name: "群聊成员昵称",
			quoted: &messagetype.Message{
				ID: 82, Content: "原消息",
				Sender: &contacttype.Contact{Username: "room@chatroom", Nickname: "会话昵称"},
				Member: &chatroomtype.Member{Username: "member-bob", Nickname: "成员昵称"},
			},
			want:  "发送者 成员昵称",
			avoid: "会话昵称",
		},
		{
			name: "群聊成员账号",
			quoted: &messagetype.Message{
				ID: 82, Content: "原消息",
				Sender: &contacttype.Contact{Username: "room@chatroom", Nickname: "会话昵称"},
				Member: &chatroomtype.Member{Username: "member-bob"},
			},
			want:  "发送者 member-bob",
			avoid: "会话昵称",
		},
		{
			name: "单聊回退发送者昵称",
			quoted: &messagetype.Message{
				ID: 82, Content: "原消息",
				Sender: &contacttype.Contact{Username: "alice", Nickname: "张三"},
			},
			want: "发送者 张三",
		},
		{
			name: "单聊回退发送者账号",
			quoted: &messagetype.Message{
				ID: 82, Content: "原消息",
				Sender: &contacttype.Contact{Username: "alice"},
			},
			want: "发送者 alice",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			summary := quotedMessageSummary(test.quoted)
			if !strings.Contains(summary, test.want) || (test.avoid != "" && strings.Contains(summary, test.avoid)) {
				t.Fatalf("quotedMessageSummary() = %q, want %q without %q", summary, test.want, test.avoid)
			}
		})
	}
}

// TestMessageMentionsBotKeepsPlainMessageBehavior 验证无引用普通消息不因发送者字段被误判为提及机器人
func TestMessageMentionsBotKeepsPlainMessageBehavior(t *testing.T) {
	instance := &pigPlugin{selfUsername: "bot-account"}
	incoming := &messagetype.Message{
		Sender:  &contacttype.Contact{Username: "alice"},
		Content: "普通消息",
		Data:    &messagetype.Message_Text{Text: &messagetype.Text{Content: "普通消息"}},
	}
	if instance.messageMentionsBot(incoming, nil) {
		t.Fatal("无引用普通消息不应被判定为提及机器人")
	}
	if prompt := promptForMessage(incoming); prompt != "普通消息" {
		t.Fatalf("无引用普通消息提示词发生变化：%q", prompt)
	}
}

// TestTaskIsStaleScopesConversationReset 验证单会话重置不会使其他会话任务失效
func TestTaskIsStaleScopesConversationReset(t *testing.T) {
	instance := &pigPlugin{
		resetEpoch:        3,
		conversationEpoch: map[string]uint64{"room-a": 2, "room-b": 5},
	}
	roomATask := messageTask{conversation: "room-a", resetEpoch: 3, conversationEpoch: 2}
	roomBTask := messageTask{conversation: "room-b", resetEpoch: 3, conversationEpoch: 5}
	if instance.taskIsStale(roomATask) || instance.taskIsStale(roomBTask) {
		t.Fatal("当前任务不应被视为过期")
	}
	instance.mu.Lock()
	instance.conversationEpoch["room-a"]++
	instance.mu.Unlock()
	if !instance.taskIsStale(roomATask) {
		t.Fatal("已重置会话的旧任务应失效")
	}
	if instance.taskIsStale(roomBTask) {
		t.Fatal("重置其他会话不应使该会话任务失效")
	}
	instance.mu.Lock()
	instance.resetEpoch++
	instance.mu.Unlock()
	if !instance.taskIsStale(roomBTask) {
		t.Fatal("全局重置应使所有旧任务失效")
	}
}

// TestMessageMentionsBotRecognizesStructuredMention 验证结构化提及机器人账号
func TestMessageMentionsBotRecognizesStructuredMention(t *testing.T) {
	instance := &pigPlugin{selfUsername: "bot-account"}
	incoming := &messagetype.Message{
		Data: &messagetype.Message_Text{Text: &messagetype.Text{Reminds: []string{"other", "bot-account"}}},
	}
	if !instance.messageMentionsBot(incoming, nil) {
		t.Fatal("messageMentionsBot() missed a structured mention")
	}
}
