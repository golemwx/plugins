package bot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	reminderdata "github.com/golemwx/plugins/pig/reminders"
	"github.com/golemwx/sdk/business/message"
	chatroomtype "github.com/golemwx/sdk/types/chatroom"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
)

type reminderMessageRecorder struct {
	sent []*messagetype.Message
}

func (recorder *reminderMessageRecorder) Send(_ context.Context, outgoing *messagetype.Message) (*messagetype.Receipt, error) {
	recorder.sent = append(recorder.sent, outgoing)
	return nil, nil
}

func (*reminderMessageRecorder) Revoke(context.Context, string, uint64) error { return nil }

var _ message.Ability = (*reminderMessageRecorder)(nil)

func TestLegacyReminderWithoutConversationIsNotSentPrivately(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	records, err := json.Marshal([]reminderdata.Reminder{{
		ID: strings.Repeat("a", 32), Target: "alice", Content: "旧提醒", DueAt: time.Now().Add(-time.Second),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "reminders.json"), records, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := reminderdata.NewStore(root)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	items := reopened.List("alice")
	if len(items) != 1 || !items[0].Failed || len(reopened.Due(time.Now())) != 0 {
		t.Fatalf("legacy reminder = %+v, want failed and not sendable", items)
	}
	recorder := &reminderMessageRecorder{}
	instance := &pigPlugin{Messages: recorder, reminders: reopened}
	instance.deliverDueReminders(context.Background())
	if len(recorder.sent) != 0 {
		t.Fatalf("sent legacy reminders = %d, want 0", len(recorder.sent))
	}
}

func TestReminderTargetUsesGroupMessageAuthor(t *testing.T) {
	incoming := &messagetype.Message{
		Member: &chatroomtype.Member{Username: "alice", DisplayName: "群内小 Alice", Chatroom: "room@chatroom"},
		Sender: &contacttype.Contact{Username: "room@chatroom"},
	}
	if got := reminderTarget(incoming); got != "alice" {
		t.Fatalf("reminderTarget() = %q, want group author alice", got)
	}
	if got := reminderMentionName(incoming); got != "群内小 Alice" {
		t.Fatalf("reminderMentionName() = %q, want the member display name", got)
	}
}

func TestCreateGroupReminderKeepsTheOriginalChatroom(t *testing.T) {
	store, err := reminderdata.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	instance := &pigPlugin{reminders: store}
	incoming := &messagetype.Message{
		Member: &chatroomtype.Member{Username: "alice", DisplayName: "群内 Alice", Chatroom: "room@chatroom"},
		Sender: &contacttype.Contact{Username: "room@chatroom"},
	}
	item, err := instance.createReminder(incoming, 60, "该睡觉了")
	if err != nil {
		t.Fatalf("createReminder() error = %v", err)
	}
	if item.Target != "alice" || item.Conversation != "room@chatroom" || !item.IsGroup || item.MentionName != "群内 Alice" {
		t.Fatalf("group reminder = %+v, want owner alice in room@chatroom", item)
	}
}

func TestDeliverDueReminderSendsAndRemovesIt(t *testing.T) {
	store, err := reminderdata.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dueAt := time.Now().Add(time.Minute)
	if _, err := store.Add("alice", "该睡觉了", dueAt); err != nil {
		t.Fatal(err)
	}
	recorder := &reminderMessageRecorder{}
	instance := &pigPlugin{Messages: recorder, reminders: store}
	instance.deliverDueRemindersAt(context.Background(), dueAt.Add(time.Second))
	if len(recorder.sent) != 1 {
		t.Fatalf("sent messages = %d, want 1", len(recorder.sent))
	}
	sent := recorder.sent[0]
	if sent.GetReceiver().GetUsername() != "alice" || sent.GetText().GetContent() != "该睡觉了" {
		t.Fatalf("sent reminder = %v", sent)
	}
	if len(store.List("alice")) != 0 {
		t.Fatal("successfully sent reminder remains pending")
	}
}

func TestDeliverDueGroupReminderMentionsTheAuthor(t *testing.T) {
	store, err := reminderdata.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dueAt := time.Now().Add(time.Minute)
	if _, err := store.AddForConversation("alice", "room@chatroom", "群内 Alice", true, "该睡觉了", dueAt); err != nil {
		t.Fatal(err)
	}
	recorder := &reminderMessageRecorder{}
	instance := &pigPlugin{Messages: recorder, reminders: store}
	instance.deliverDueRemindersAt(context.Background(), dueAt.Add(time.Second))
	if len(recorder.sent) != 1 {
		t.Fatalf("sent messages = %d, want 1", len(recorder.sent))
	}
	sent := recorder.sent[0]
	if sent.GetReceiver().GetUsername() != "room@chatroom" || sent.GetText().GetContent() != "@群内 Alice 该睡觉了" ||
		len(sent.GetText().GetReminds()) != 1 || sent.GetText().GetReminds()[0] != "alice" {
		t.Fatalf("sent group reminder = %v", sent)
	}
	if len(store.List("alice")) != 0 {
		t.Fatal("successfully sent group reminder remains pending")
	}
}
