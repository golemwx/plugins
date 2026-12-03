package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/golemwx/sdk/topic"
	chatroomtype "github.com/golemwx/sdk/types/chatroom"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// openTestStore 在测试临时目录中创建 SQLite 存储
func openTestStore(test *testing.T, dataDir string) *messageStore {
	test.Helper()
	store, err := openMessageStore(context.Background(), dataDir)
	if err != nil {
		test.Fatalf("openMessageStore() error = %v", err)
	}
	test.Cleanup(func() {
		if err := store.Close(); err != nil {
			test.Errorf("Close() error = %v", err)
		}
	})
	return store
}

// textEvent 构造带会话和发言者信息的文本消息事件
func textEvent(eventID, conversation, actor, content string, at time.Time) *eventtype.Event {
	message := &messagetype.Message{
		ID:        uint64(at.UnixNano()),
		Type:      &messagetype.Type{Desc: "文本", Topic: topic.MessageText},
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: conversation, Type: contacttype.TypeChatroom},
		Member:    &chatroomtype.Member{Username: actor},
		Content:   content,
		Timestamp: timestamppb.New(at),
		Data:      &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	}
	return &eventtype.Event{
		ID:        eventID,
		Topic:     topic.MessageText,
		Timestamp: timestamppb.New(at),
		Data:      &eventtype.Event_Message{Message: message},
	}
}

// TestMessageStorePersistsFullMessageAndDeduplicatesEvent 验证完整 protobuf 消息持久化及事件去重
func TestMessageStorePersistsFullMessageAndDeduplicatesEvent(test *testing.T) {
	dataDir := filepath.Join(test.TempDir(), "statistics")
	store := openTestStore(test, dataDir)
	instance := &statisticsPlugin{store: store}
	at := time.Date(2026, 11, 29, 9, 30, 0, 123456789, time.UTC)
	event := textEvent("evt-1", "room@chatroom", "alice", "保留完整消息", at)
	event.GetMessage().Raw = "原始消息数据"
	instance.OnObserve(context.Background(), event)
	instance.OnObserve(context.Background(), event)

	records, err := store.History(context.Background(), "room@chatroom", 10)
	if err != nil {
		test.Fatalf("History() error = %v", err)
	}
	if len(records) != 1 {
		test.Fatalf("记录数 = %d, want 1", len(records))
	}
	if !proto.Equal(records[0].Message, event.GetMessage()) {
		test.Fatalf("还原消息 = %v, want %v", records[0].Message, event.GetMessage())
	}
	if records[0].EventID != "evt-1" || records[0].Actor != "alice" || !records[0].CreatedAt.Equal(at) {
		test.Fatalf("记录索引字段无效: %+v", records[0])
	}
}

// TestMessageStoreRestoresHistoryAfterReopen 验证关闭并重开数据库后仍可查询历史
func TestMessageStoreRestoresHistoryAfterReopen(test *testing.T) {
	dataDir := filepath.Join(test.TempDir(), "statistics")
	store := openTestStore(test, dataDir)
	at := time.Date(2026, 11, 28, 23, 59, 0, 0, time.UTC)
	record, ok := recordFromEvent(textEvent("evt-restart", "room@chatroom", "alice", "重启后仍在", at))
	if !ok {
		test.Fatal("recordFromEvent() rejected a valid message")
	}
	if err := store.Append(context.Background(), record); err != nil {
		test.Fatalf("Append() error = %v", err)
	}
	if err := store.Close(); err != nil {
		test.Fatalf("Close() error = %v", err)
	}

	reopened, err := openMessageStore(context.Background(), dataDir)
	if err != nil {
		test.Fatalf("reopen message store: %v", err)
	}
	test.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			test.Errorf("reopened Close() error = %v", err)
		}
	})
	records, err := reopened.History(context.Background(), "room@chatroom", 10)
	if err != nil {
		test.Fatalf("History() after reopen error = %v", err)
	}
	if len(records) != 1 || records[0].Content != "重启后仍在" {
		test.Fatalf("重启后历史记录 = %+v", records)
	}
}

// TestMessageStoreQueriesRankingsDetailsAndHistory 验证统计聚合及历史顺序
func TestMessageStoreQueriesRankingsDetailsAndHistory(test *testing.T) {
	store := openTestStore(test, test.TempDir())
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	instance := &statisticsPlugin{store: store}
	for _, event := range []*eventtype.Event{
		textEvent("evt-a1", "room@chatroom", "alice", "第一条", base),
		textEvent("evt-b1", "room@chatroom", "bob", "第二条", base.Add(time.Minute)),
		textEvent("evt-a2", "room@chatroom", "alice", "第三条", base.Add(2*time.Minute)),
	} {
		instance.OnObserve(context.Background(), event)
	}

	rankings, err := store.Rankings(context.Background(), "room@chatroom", 10)
	if err != nil {
		test.Fatalf("Rankings() error = %v", err)
	}
	if len(rankings) != 2 || rankings[0].Actor != "alice" || rankings[0].Count != 2 || !rankings[0].Last.Equal(base.Add(2*time.Minute)) {
		test.Fatalf("排行 = %+v", rankings)
	}
	detail, err := store.MemberDetail(context.Background(), "room@chatroom", "alice")
	if err != nil {
		test.Fatalf("MemberDetail() error = %v", err)
	}
	if detail == nil || detail.Count != 2 || !detail.First.Equal(base) || !detail.Last.Equal(base.Add(2*time.Minute)) {
		test.Fatalf("成员详情 = %+v", detail)
	}
	history, err := store.History(context.Background(), "room@chatroom", 2)
	if err != nil {
		test.Fatalf("History() error = %v", err)
	}
	if len(history) != 2 || history[0].Content != "第二条" || history[1].Content != "第三条" {
		test.Fatalf("最近历史 = %+v", history)
	}
}

// TestMessageStoreHandlesConcurrentObservation 验证并发观察投递不会丢失消息
func TestMessageStoreHandlesConcurrentObservation(test *testing.T) {
	store := openTestStore(test, test.TempDir())
	instance := &statisticsPlugin{store: store}
	base := time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC)
	var group sync.WaitGroup
	for index := range 16 {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			instance.OnObserve(context.Background(), textEvent(
				fmt.Sprintf("evt-%02d", index), "room@chatroom", "alice", "并发消息", base.Add(time.Duration(index)*time.Second),
			))
		}(index)
	}
	group.Wait()

	detail, err := store.MemberDetail(context.Background(), "room@chatroom", "alice")
	if err != nil {
		test.Fatalf("MemberDetail() error = %v", err)
	}
	if detail == nil || detail.Count != 16 {
		test.Fatalf("并发写入条数 = %+v, want 16", detail)
	}
}

// TestMessageParticipantsHandlesDirectAndOutboundMessages 验证私聊与机器人发出消息的会话归属
func TestMessageParticipantsHandlesDirectAndOutboundMessages(test *testing.T) {
	tests := []struct {
		name    string               // 用例名称
		message *messagetype.Message // 输入消息
		wantCon string               // 预期会话
		wantAct string               // 预期发言者
	}{
		{
			name: "入站私聊",
			message: &messagetype.Message{
				Direction: messagetype.DirectionInbound,
				Sender:    &contacttype.Contact{Username: "alice", Type: contacttype.TypeFriend},
			},
			wantCon: "alice",
			wantAct: "alice",
		},
		{
			name: "机器人发出的私聊",
			message: &messagetype.Message{
				Direction: messagetype.DirectionOutbound,
				Sender:    &contacttype.Contact{Username: "self", Type: contacttype.TypeSelf},
				Receiver:  &contacttype.Contact{Username: "alice", Type: contacttype.TypeFriend},
			},
			wantCon: "alice",
			wantAct: "self",
		},
		{
			name: "缺失群成员仍保留会话",
			message: &messagetype.Message{
				Sender: &contacttype.Contact{Username: "room@chatroom", Type: contacttype.TypeChatroom},
			},
			wantCon: "room@chatroom",
		},
	}
	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			conversation, actor := messageParticipants(testCase.message)
			if conversation != testCase.wantCon || actor != testCase.wantAct {
				test.Fatalf("messageParticipants() = (%q, %q), want (%q, %q)", conversation, actor, testCase.wantCon, testCase.wantAct)
			}
		})
	}
}

// TestMessageTimestampUsesValidFallbacks 验证消息时间、事件时间和当前时间的回退顺序
func TestMessageTimestampUsesValidFallbacks(test *testing.T) {
	messageTime := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	eventTime := messageTime.Add(time.Minute)
	if got := messageTimestamp(timestamppb.New(messageTime), timestamppb.New(eventTime)); !got.Equal(messageTime) {
		test.Fatalf("消息时间 = %s, want %s", got, messageTime)
	}
	if got := messageTimestamp(nil, timestamppb.New(eventTime)); !got.Equal(eventTime) {
		test.Fatalf("事件时间 = %s, want %s", got, eventTime)
	}
	if got := messageTimestamp(nil, nil); got.IsZero() {
		test.Fatal("缺少时间戳时返回了零时间")
	}
}
