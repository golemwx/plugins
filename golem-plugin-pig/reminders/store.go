package reminders

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/plugins/pig/storage"
)

const (
	MaxCount        = 1000
	MaxTextBytes    = 1024
	MaxTargetBytes  = 256
	MaxSendAttempts = 5
	MaxDuration     = 365 * 24 * time.Hour
)

const baseRetryInterval = time.Minute

// Reminder 保存一次性提醒及其原始会话投递信息。
type Reminder struct {
	ID            string    `json:"id"`
	Target        string    `json:"target"`
	Conversation  string    `json:"conversation,omitempty"`
	MentionName   string    `json:"mention_name,omitempty"`
	IsGroup       bool      `json:"is_group,omitempty"`
	Content       string    `json:"content"`
	DueAt         time.Time `json:"due_at"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	Attempts      int       `json:"attempts,omitempty"`
	Failed        bool      `json:"failed,omitempty"`
}

// Store 持久化待发送提醒。
type Store struct {
	mu    sync.Mutex
	path  string
	items map[string]Reminder
}

// NewStore 加载数据目录中的提醒。
func NewStore(dataDir string) (*Store, error) {
	path := filepath.Join(dataDir, "state", "reminders.json")
	store := &Store{path: path, items: make(map[string]Reminder)}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 2*1024*1024 {
		return nil, errors.New("提醒存储必须是小于 2 MiB 的普通文件")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []Reminder
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("解析提醒存储: %w", err)
	}
	if len(records) > MaxCount {
		return nil, fmt.Errorf("提醒数量超过 %d 条上限", MaxCount)
	}
	for _, record := range records {
		if record.Conversation == "" {
			record.Failed = true
		}
		if !validReminder(record) {
			return nil, fmt.Errorf("提醒存储包含无效记录 %s", record.ID)
		}
		store.items[record.ID] = record
	}
	return store, nil
}

// Add 创建默认投递给当前发起人的私聊提醒。
func (store *Store) Add(target, content string, dueAt time.Time) (Reminder, error) {
	return store.AddForConversation(target, target, "", false, content, dueAt)
}

// AddForConversation 创建绑定到来源会话的提醒。
func (store *Store) AddForConversation(target, conversation, mentionName string, isGroup bool, content string, dueAt time.Time) (Reminder, error) {
	target = strings.TrimSpace(target)
	conversation = strings.TrimSpace(conversation)
	mentionName = strings.TrimSpace(mentionName)
	content = strings.TrimSpace(content)
	if target == "" || len(target) > MaxTargetBytes {
		return Reminder{}, errors.New("提醒对象无效")
	}
	if conversation == "" || len(conversation) > MaxTargetBytes || len(mentionName) > MaxTargetBytes || isGroup && mentionName == "" {
		return Reminder{}, errors.New("提醒会话或群成员信息无效")
	}
	if content == "" || len(content) > MaxTextBytes {
		return Reminder{}, fmt.Errorf("提醒内容不能为空且不能超过 %d 字节", MaxTextBytes)
	}
	if !dueAt.After(time.Now()) || dueAt.After(time.Now().Add(MaxDuration)) {
		return Reminder{}, errors.New("提醒时间必须在现在之后的一年以内")
	}
	id, err := newReminderID()
	if err != nil {
		return Reminder{}, err
	}
	item := Reminder{
		ID: id, Target: target, Conversation: conversation, MentionName: mentionName,
		IsGroup: isGroup, Content: content, DueAt: dueAt.UTC(),
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.items) >= MaxCount {
		return Reminder{}, fmt.Errorf("待办提醒已达到 %d 条上限", MaxCount)
	}
	store.items[id] = item
	if err := store.writeLocked(); err != nil {
		delete(store.items, id)
		return Reminder{}, fmt.Errorf("保存提醒: %w", err)
	}
	return item, nil
}

// Due 返回指定时间前到期且可投递的提醒。
func (store *Store) Due(now time.Time) []Reminder {
	store.mu.Lock()
	defer store.mu.Unlock()
	var result []Reminder
	for _, item := range store.items {
		if item.Failed || item.DueAt.After(now) || item.NextAttemptAt.After(now) {
			continue
		}
		result = append(result, item)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].DueAt.Before(result[right].DueAt) })
	return result
}

// Complete 删除已成功发送的提醒。
func (store *Store) Complete(id string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	item, exists := store.items[id]
	if !exists {
		return nil
	}
	delete(store.items, id)
	if err := store.writeLocked(); err != nil {
		item.Failed = true
		store.items[id] = item
		return err
	}
	return nil
}

// Retry 持久化一次发送失败后的退避状态。
func (store *Store) Retry(id string, now time.Time) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	item, exists := store.items[id]
	if !exists {
		return nil
	}
	original := item
	item.Attempts++
	if item.Attempts >= MaxSendAttempts {
		item.Failed = true
	} else {
		backoff := baseRetryInterval * time.Duration(1<<min(item.Attempts-1, 6))
		item.NextAttemptAt = now.Add(backoff).UTC()
	}
	store.items[id] = item
	if err := store.writeLocked(); err != nil {
		original.Attempts++
		original.Failed = true
		store.items[id] = original
		return err
	}
	return nil
}

// Cancel 仅允许提醒发起人取消自己的提醒。
func (store *Store) Cancel(id, target string) (bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	item, exists := store.items[id]
	if !exists || item.Target != target {
		return false, nil
	}
	delete(store.items, id)
	if err := store.writeLocked(); err != nil {
		store.items[id] = item
		return false, fmt.Errorf("持久化取消操作失败: %w", err)
	}
	return true, nil
}

// List 返回指定发起人的全部提醒。
func (store *Store) List(target string) []Reminder {
	store.mu.Lock()
	defer store.mu.Unlock()
	var result []Reminder
	for _, item := range store.items {
		if item.Target == target {
			result = append(result, item)
		}
	}
	sort.Slice(result, func(left, right int) bool { return result[left].DueAt.Before(result[right].DueAt) })
	return result
}

func (store *Store) writeLocked() error {
	records := make([]Reminder, 0, len(store.items))
	for _, item := range store.items {
		records = append(records, item)
	}
	sort.Slice(records, func(left, right int) bool { return records[left].DueAt.Before(records[right].DueAt) })
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return storage.WriteAtomicFile(store.path, data, 0o600)
}

func validReminder(item Reminder) bool {
	return item.ID != "" && len(item.ID) == 32 && item.Target != "" && len(item.Target) <= MaxTargetBytes &&
		len(item.Conversation) <= MaxTargetBytes && len(item.MentionName) <= MaxTargetBytes &&
		(!item.IsGroup || item.Conversation != "" && item.MentionName != "") &&
		item.Content != "" && len(item.Content) <= MaxTextBytes && !item.DueAt.IsZero() && item.Attempts >= 0
}

func newReminderID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("生成提醒编号: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
