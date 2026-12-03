package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
)

// TestConversationStorePersistsAndProjects 验证事件关联、投影筛选和重启恢复
func TestConversationStorePersistsAndProjects(t *testing.T) {
	root := t.TempDir()
	store, err := NewStore(root)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	if err := store.Append(testMessageEvent("inbound-1", "room@chatroom", messagetype.DirectionInbound, 11, "hello")); err != nil {
		t.Fatalf("Append(inbound) error = %v", err)
	}
	if err := store.Append(testMessageEvent("outbound-agent", "room@chatroom", messagetype.DirectionOutbound, 12, "reply")); err != nil {
		t.Fatalf("Append(outbound) error = %v", err)
	}
	if err := store.MarkAgentMessage("room@chatroom", 12); err != nil {
		t.Fatalf("MarkAgentMessage() error = %v", err)
	}
	if !store.IsAgentMessage("room@chatroom", 12) || store.IsAgentMessage("alice", 12) {
		t.Fatal("IsAgentMessage() did not enforce the conversation scope")
	}
	if store.LastAgentMessage("room@chatroom") != 12 {
		t.Fatal("LastAgentMessage() did not return the latest PiG message")
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	record, err := store.WaitForEvent(ctx, "inbound-1", time.Second)
	if err != nil || record.Text != "hello" {
		t.Fatalf("WaitForEvent() = (%+v, %v), want hello event", record, err)
	}
	projectable, err := store.ProjectableEvents("room@chatroom", "inbound-1")
	if err != nil || len(projectable) != 0 {
		t.Fatalf("ProjectableEvents(excluded current) = (%d, %v), want none", len(projectable), err)
	}
	projectable, err = store.ProjectableEvents("room@chatroom", "")
	if err != nil || len(projectable) != 1 || projectable[0].EventID != "inbound-1" {
		t.Fatalf("ProjectableEvents() = (%+v, %v), want only inbound event", projectable, err)
	}
	if err := store.MarkProjected("room@chatroom", "inbound-1"); err != nil {
		t.Fatalf("MarkProjected() error = %v", err)
	}
	if err := store.MarkProcessed("room@chatroom", "inbound-1"); err != nil {
		t.Fatalf("MarkProcessed() error = %v", err)
	}

	restored, err := NewStore(root)
	if err != nil {
		t.Fatalf("restore conversation store: %v", err)
	}
	if restored.LastAgentMessage("room@chatroom") != 12 {
		t.Fatal("LastAgentMessage() did not restore the latest PiG message")
	}
	projectable, err = restored.ProjectableEvents("room@chatroom", "")
	if err != nil || len(projectable) != 0 {
		t.Fatalf("restored ProjectableEvents() = (%d, %v), want none", len(projectable), err)
	}

	path := filepath.Join(root, "state", "conversations", Hash("room@chatroom")+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read conversation log: %v", err)
	}
	var persisted map[string]json.RawMessage
	firstLine, _, _ := bytes.Cut(data, []byte{'\n'})
	if err := json.Unmarshal(firstLine, &persisted); err != nil {
		t.Fatalf("decode conversation log: %v", err)
	}
	if _, exists := persisted["payload"]; exists {
		t.Fatal("conversation log unexpectedly contains the raw protocol payload")
	}

	if err := restored.ResetAll(); err != nil {
		t.Fatalf("ResetAll() error = %v", err)
	}
	if restored.IsAgentMessage("room@chatroom", 12) {
		t.Fatal("ResetAll() retained PiG message ownership")
	}
	if restored.LastAgentMessage("room@chatroom") != 0 {
		t.Fatal("ResetAll() retained the latest PiG message")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("conversation log after ResetAll() stat error = %v, want not-exist", err)
	}
}

// testMessageEvent 构造供会话存储测试使用的消息事件
func testMessageEvent(eventID, conversation string, direction messagetype.Direction, messageID uint64, content string) *eventtype.Event {
	message := &messagetype.Message{
		ID:        messageID,
		Direction: direction,
		Content:   content,
		Type:      &messagetype.Type{Desc: "text"},
		Data:      &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	}
	if direction == messagetype.DirectionInbound {
		message.Sender = &contacttype.Contact{Username: conversation}
	} else {
		message.Receiver = &contacttype.Contact{Username: conversation}
	}
	return &eventtype.Event{ID: eventID, Topic: "message.text", Data: &eventtype.Event_Message{Message: message}}
}
