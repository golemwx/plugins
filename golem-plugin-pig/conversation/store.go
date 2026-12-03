package conversation

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
)

// conversationRecord 持久化 Golem 消息事件与模型可见摘要
type Record struct {
	EventID      string            `json:"event_id"`               // Frame 事件标识
	Topic        string            `json:"topic"`                  // 具体消息主题
	Conversation string            `json:"conversation,omitempty"` // 会话标识
	IsGroup      bool              `json:"is_group,omitempty"`     // 是否群聊
	Direction    int32             `json:"direction"`              // 消息方向
	MessageID    uint64            `json:"message_id,omitempty"`   // Golem 消息标识
	Timestamp    int64             `json:"timestamp"`              // Unix 毫秒时间戳
	SenderID     string            `json:"sender_id,omitempty"`    // 发言者标识
	SenderName   string            `json:"sender_name,omitempty"`  // 发言者显示名称
	Kind         string            `json:"kind"`                   // 消息类型描述
	Text         string            `json:"text,omitempty"`         // 消息正文
	Media        []MediaDescriptor `json:"media,omitempty"`        // 媒体元数据摘要
}

// mediaDescriptor 保存可供当前任务工具引用的媒体元数据
type MediaDescriptor struct {
	Kind string `json:"kind"`           // 媒体类别
	Name string `json:"name,omitempty"` // 文件名
	Size int64  `json:"size,omitempty"` // 文件字节数
	Type string `json:"type,omitempty"` // 媒体格式
}

// conversationIndexRecord 将会话标识与事件索引共同持久化
type conversationIndexRecord struct {
	Conversation string `json:"conversation"` // 会话标识
	Value        string `json:"value"`        // 事件或索引值
}

// agentMessageIndexRecord 记录 PiG 发送回执对应的 Golem 消息编号
type agentMessageIndexRecord struct {
	Conversation string `json:"conversation"` // 会话标识
	MessageID    uint64 `json:"message_id"`   // Golem 消息标识
}

// conversationStore 保存事件日志、待投影事件和 PiG 出站关联
type Store struct {
	root      string                         // 插件数据根目录
	mu        sync.Mutex                     // 保护持久化索引
	records   map[string][]Record            // 按会话缓存的观察事件
	byEventID map[string]Record              // Event ID 到事件记录映射
	processed map[string]map[string]struct{} // 已加入 PiG 用户轮次的事件
	agentIDs  map[string]map[uint64]struct{} // PiG 出站消息标识
	lastAgent map[string]uint64              // 每个会话最近发送的 PiG 消息
	projected map[string]map[string]struct{} // 已投影的外部事件
	waiters   map[string]chan struct{}       // 等待 Observer 持久化的事件
}

// NewStore 加载已有事件和投影索引。
func NewStore(root string) (*Store, error) {
	store := &Store{
		root:      root,
		records:   make(map[string][]Record),
		byEventID: make(map[string]Record),
		processed: make(map[string]map[string]struct{}),
		agentIDs:  make(map[string]map[uint64]struct{}),
		lastAgent: make(map[string]uint64),
		projected: make(map[string]map[string]struct{}),
		waiters:   make(map[string]chan struct{}),
	}
	if err := store.loadConversationRecords(); err != nil {
		return nil, err
	}
	for name, destination := range map[string]map[string]map[string]struct{}{
		"agent-turns": store.processed,
		"projected":   store.projected,
	} {
		if err := store.loadStringIndex(name, destination); err != nil {
			return nil, err
		}
	}
	if err := store.loadAgentIDs(); err != nil {
		return nil, err
	}
	return store, nil
}

// Append 持久化一条观察事件并唤醒等待当前消息的 Worker
func (store *Store) Append(event *eventtype.Event) error {
	if event == nil || event.GetMessage() == nil {
		return nil
	}
	record, err := makeConversationRecord(event)
	if err != nil {
		return err
	}
	path := filepath.Join(store.root, "state", "conversations", Hash(record.Conversation)+".jsonl")
	if record.Conversation == "" {
		path = filepath.Join(store.root, "state", "events.jsonl")
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("编码观察事件: %w", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := appendJSONLine(path, data); err != nil {
		return fmt.Errorf("写入观察事件: %w", err)
	}
	store.records[record.Conversation] = append(store.records[record.Conversation], record)
	if record.EventID != "" {
		store.byEventID[record.EventID] = record
		if waiter := store.waiters[record.EventID]; waiter != nil {
			close(waiter)
			delete(store.waiters, record.EventID)
		}
	}
	return nil
}

// WaitForEvent 等待 Observer 将指定事件写入会话日志
func (store *Store) WaitForEvent(ctx context.Context, eventID string, timeout time.Duration) (Record, error) {
	if eventID == "" {
		return Record{}, errors.New("事件标识不能为空")
	}
	store.mu.Lock()
	if record, exists := store.byEventID[eventID]; exists {
		store.mu.Unlock()
		return record, nil
	}
	waiter := store.waiters[eventID]
	if waiter == nil {
		waiter = make(chan struct{})
		store.waiters[eventID] = waiter
	}
	store.mu.Unlock()

	waitContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-waiter:
		store.mu.Lock()
		record, exists := store.byEventID[eventID]
		store.mu.Unlock()
		if !exists {
			return Record{}, errors.New("观察事件未持久化")
		}
		return record, nil
	case <-waitContext.Done():
		store.mu.Lock()
		if store.waiters[eventID] == waiter {
			delete(store.waiters, eventID)
		}
		store.mu.Unlock()
		return Record{}, waitContext.Err()
	}
}

// MarkProcessed 记录已送入 PiG Session 的源消息事件
func (store *Store) MarkProcessed(conversation, eventID string) error {
	return store.appendStringIndex("agent-turns", conversation, eventID, store.processed)
}

// MarkAgentMessage 关联 PiG 回复的 Golem 服务端消息 ID
func (store *Store) MarkAgentMessage(conversation string, messageID uint64) error {
	if messageID == 0 {
		return nil
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.agentIDs[conversation] == nil {
		store.agentIDs[conversation] = make(map[uint64]struct{})
	}
	if _, exists := store.agentIDs[conversation][messageID]; exists {
		return nil
	}
	path := filepath.Join(store.root, "state", "agent-messages", Hash(conversation)+".jsonl")
	data, err := json.Marshal(agentMessageIndexRecord{Conversation: conversation, MessageID: messageID})
	if err != nil {
		return err
	}
	if err := appendJSONLine(path, data); err != nil {
		return fmt.Errorf("写入 Agent 出站消息关联: %w", err)
	}
	store.agentIDs[conversation][messageID] = struct{}{}
	store.lastAgent[conversation] = messageID
	return nil
}

// IsAgentMessage 检查消息是否由 PiG 在指定会话中发送
func (store *Store) IsAgentMessage(conversation string, messageID uint64) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	_, exists := store.agentIDs[conversation][messageID]
	return exists
}

// LastAgentMessage 返回当前会话最近发送的 PiG 消息 ID
func (store *Store) LastAgentMessage(conversation string) uint64 {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.lastAgent[conversation]
}

// ProjectableEvents 取得尚未写入 PiG 上下文的其他会话消息
func (store *Store) ProjectableEvents(conversation, excludeEventID string) ([]Record, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	var selected []Record
	for _, record := range store.records[conversation] {
		if record.EventID == "" || record.Direction != int32(messagetype.DirectionInbound) && record.Direction != int32(messagetype.DirectionOutbound) {
			continue
		}
		if record.EventID == excludeEventID {
			continue
		}
		if _, exists := store.projected[conversation][record.EventID]; exists {
			continue
		}
		if _, exists := store.processed[conversation][record.EventID]; exists {
			continue
		}
		if record.Direction == int32(messagetype.DirectionOutbound) {
			if _, exists := store.agentIDs[conversation][record.MessageID]; exists {
				continue
			}
		}
		selected = append(selected, record)
	}
	return selected, nil
}

// MarkProjected 持久化外部事件已追加到 PiG transcript 的状态
func (store *Store) MarkProjected(conversation, eventID string) error {
	return store.appendStringIndex("projected", conversation, eventID, store.projected)
}

// ResetConversation 删除指定会话的事件日志和关联索引
func (store *Store) ResetConversation(conversation string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	hash := Hash(conversation)
	paths := []string{
		filepath.Join(store.root, "state", "conversations", hash+".jsonl"),
		filepath.Join(store.root, "state", "agent-turns", hash+".jsonl"),
		filepath.Join(store.root, "state", "projected", hash+".jsonl"),
		filepath.Join(store.root, "state", "agent-messages", hash+".jsonl"),
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for eventID, record := range store.byEventID {
		if record.Conversation == conversation {
			delete(store.byEventID, eventID)
			if waiter := store.waiters[eventID]; waiter != nil {
				close(waiter)
				delete(store.waiters, eventID)
			}
		}
	}
	delete(store.records, conversation)
	delete(store.processed, conversation)
	delete(store.projected, conversation)
	delete(store.agentIDs, conversation)
	delete(store.lastAgent, conversation)
	return nil
}

// ResetAll 删除所有会话事件日志和关联索引
func (store *Store) ResetAll() error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := os.Remove(filepath.Join(store.root, "state", "events.jsonl")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range []string{"conversations", "agent-turns", "projected", "agent-messages"} {
		directory := filepath.Join(store.root, "state", name)
		entries, err := os.ReadDir(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil {
				return err
			}
		}
	}
	for eventID, waiter := range store.waiters {
		close(waiter)
		delete(store.waiters, eventID)
	}
	clear(store.records)
	clear(store.byEventID)
	clear(store.processed)
	clear(store.projected)
	clear(store.agentIDs)
	clear(store.lastAgent)
	return nil
}

// appendStringIndex 追加一个会话级事件标记并避免重复写入索引
func (store *Store) appendStringIndex(name, conversation, value string, index map[string]map[string]struct{}) error {
	if value == "" {
		return errors.New("事件标识不能为空")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.appendStringIndexLocked(name, conversation, value, index)
}

// appendStringIndexLocked 在持有存储锁时追加会话级事件标记
func (store *Store) appendStringIndexLocked(name, conversation, value string, index map[string]map[string]struct{}) error {
	if index[conversation] == nil {
		index[conversation] = make(map[string]struct{})
	}
	if _, exists := index[conversation][value]; exists {
		return nil
	}
	path := filepath.Join(store.root, "state", name, Hash(conversation)+".jsonl")
	data, err := json.Marshal(conversationIndexRecord{Conversation: conversation, Value: value})
	if err != nil {
		return err
	}
	if err := appendJSONLine(path, data); err != nil {
		return fmt.Errorf("写入会话事件索引: %w", err)
	}
	index[conversation][value] = struct{}{}
	return nil
}

// loadConversationRecords 从会话分片恢复观察事件
func (store *Store) loadConversationRecords() error {
	paths, err := filepath.Glob(filepath.Join(store.root, "state", "conversations", "*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			var record Record
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				_ = file.Close()
				return fmt.Errorf("解析会话记录 %s: %w", filepath.Base(path), err)
			}
			store.records[record.Conversation] = append(store.records[record.Conversation], record)
			if record.EventID != "" {
				store.byEventID[record.EventID] = record
			}
		}
		scanErr := scanner.Err()
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// loadStringIndex 恢复已处理或已投影的事件标识
func (store *Store) loadStringIndex(name string, destination map[string]map[string]struct{}) error {
	paths, err := filepath.Glob(filepath.Join(store.root, "state", name, "*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var record conversationIndexRecord
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				_ = file.Close()
				return fmt.Errorf("解析会话索引 %s: %w", filepath.Base(path), err)
			}
			if destination[record.Conversation] == nil {
				destination[record.Conversation] = make(map[string]struct{})
			}
			destination[record.Conversation][record.Value] = struct{}{}
		}
		scanErr := scanner.Err()
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// loadAgentIDs 恢复 PiG 回复消息 ID 以免再次投影自身消息
func (store *Store) loadAgentIDs() error {
	paths, err := filepath.Glob(filepath.Join(store.root, "state", "agent-messages", "*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var record agentMessageIndexRecord
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				_ = file.Close()
				return fmt.Errorf("解析 Agent 消息索引 %s: %w", filepath.Base(path), err)
			}
			if store.agentIDs[record.Conversation] == nil {
				store.agentIDs[record.Conversation] = make(map[uint64]struct{})
			}
			store.agentIDs[record.Conversation][record.MessageID] = struct{}{}
			store.lastAgent[record.Conversation] = record.MessageID
		}
		scanErr := scanner.Err()
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// appendJSONLine 以追加方式安全创建仅插件运行账号可读写的数据文件
func appendJSONLine(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// makeConversationRecord 从 Golem 事件提取可读摘要和原始协议消息
func makeConversationRecord(event *eventtype.Event) (Record, error) {
	incoming := event.GetMessage()
	conversation, isGroup := ForMessage(incoming)
	var timestamp time.Time
	if event.GetTimestamp() != nil {
		timestamp = event.GetTimestamp().AsTime()
	}
	if incoming.GetTimestamp() != nil {
		timestamp = incoming.GetTimestamp().AsTime()
	}
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	record := Record{
		EventID:      event.GetID(),
		Topic:        event.GetTopic(),
		Conversation: conversation,
		IsGroup:      isGroup,
		Direction:    int32(incoming.GetDirection()),
		MessageID:    incoming.GetID(),
		Timestamp:    timestamp.UnixMilli(),
		Kind:         incoming.GetType().GetDesc(),
		Text:         incoming.GetContent(),
		Media:        mediaDescriptors(incoming),
	}
	if incoming.GetMember() != nil {
		record.SenderID = incoming.GetMember().GetUsername()
		record.SenderName = incoming.GetMember().GetDisplayName()
	} else if incoming.GetSender() != nil {
		record.SenderID = incoming.GetSender().GetUsername()
		record.SenderName = incoming.GetSender().GetNickname()
	}
	return record, nil
}

// mediaDescriptors 提取消息中所有可识别的媒体元数据
func mediaDescriptors(incoming *messagetype.Message) []MediaDescriptor {
	var result []MediaDescriptor
	if image := incoming.GetImage(); image != nil && image.GetMedia() != nil {
		result = append(result, descriptorFromMedia("image", image.GetMedia(), ""))
	}
	if file := incoming.GetFile(); file != nil && file.GetMedia() != nil {
		result = append(result, descriptorFromMedia("file", file.GetMedia(), file.GetName()))
	}
	if video := incoming.GetVideo(); video != nil && video.GetMedia() != nil {
		result = append(result, descriptorFromMedia("video", video.GetMedia(), ""))
	}
	if voice := incoming.GetVoice(); voice != nil && voice.GetMedia() != nil {
		result = append(result, descriptorFromMedia("voice", voice.GetMedia(), ""))
	}
	if emoji := incoming.GetEmoji(); emoji != nil && emoji.GetMedia() != nil {
		result = append(result, descriptorFromMedia("emoji", emoji.GetMedia(), ""))
	}
	return result
}

// descriptorFromMedia 将 SDK 媒体载荷转换为日志元数据
func descriptorFromMedia(kind string, media *messagetype.Media, name string) MediaDescriptor {
	return MediaDescriptor{Kind: kind, Name: name, Size: media.GetSize(), Type: media.GetFormat()}
}

// Hash 生成不暴露会话标识的稳定文件名。
func Hash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

// ForMessage 从 Golem 消息中解析会话键及其类型。
func ForMessage(incoming *messagetype.Message) (string, bool) {
	if incoming == nil {
		return "", false
	}
	if pat := incoming.GetPat(); pat != nil && pat.GetConversation() != "" {
		conversation := pat.GetConversation()
		isGroup := strings.HasSuffix(conversation, "@chatroom")
		if member := incoming.GetMember(); member != nil && member.GetChatroom() == conversation {
			isGroup = true
		}
		sender := incoming.GetSender()
		isGroup = isGroup || sender.GetType() == contacttype.TypeChatroom || sender.GetChatroom() != nil
		return conversation, isGroup
	}
	if incoming.GetMember() != nil && incoming.GetMember().GetChatroom() != "" {
		return incoming.GetMember().GetChatroom(), true
	}
	target := incoming.GetSender()
	if incoming.GetDirection() == messagetype.DirectionOutbound {
		target = incoming.GetReceiver()
	}
	if target == nil || target.GetUsername() == "" {
		return "", false
	}
	key := target.GetUsername()
	isGroup := target.GetType() == contacttype.TypeChatroom || target.GetChatroom() != nil || strings.HasSuffix(key, "@chatroom")
	return key, isGroup
}
