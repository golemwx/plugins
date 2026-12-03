package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// databaseFileName 是 SQLite 数据库文件名
	databaseFileName = "messages.db"
	// databaseSchemaVersion 是当前支持的数据库结构版本
	databaseSchemaVersion = 1
)

// messageStore 使用 SQLite 保存消息及查询索引
type messageStore struct {
	db *sql.DB // 单连接 SQLite 数据库
}

// messageRecord 保存可查询字段和完整 SDK 消息
type messageRecord struct {
	ID           int64                 // 数据库记录编号
	EventID      string                // Frame 分配的事件编号
	MessageID    string                // 微信消息编号
	Topic        string                // 消息事件主题
	Conversation string                // 群或私聊会话标识
	Actor        string                // 实际发言者标识
	Direction    messagetype.Direction // 消息方向
	Content      string                // 消息正文
	CreatedAt    time.Time             // 消息发生时间
	Message      *messagetype.Message  // 完整 protobuf 消息副本
}

// memberUsage 汇总一个会话成员的消息数量和时间范围
type memberUsage struct {
	Actor string    // 成员标识
	Count int64     // 消息数量
	First time.Time // 首条消息时间
	Last  time.Time // 最近消息时间
}

// messageQuery 描述一次按会话筛选的历史查询
type messageQuery struct {
	Conversation string    // 会话标识
	Actor        string    // 可选发言者标识
	Since        time.Time // 可选起始时间
	Limit        int       // 当前页大小
	Offset       int64     // 分页偏移量
}

// openMessageStore 创建插件数据目录并打开 SQLite 数据库
func openMessageStore(ctx context.Context, dataDir string) (*messageStore, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("消息数据目录不能为空")
	}
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("解析消息数据目录: %w", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("创建消息数据目录: %w", err)
	}
	databasePath := filepath.Join(root, databaseFileName)
	path := filepath.ToSlash(databasePath)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: "_pragma=busy_timeout(5000)&_txlock=immediate",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 数据库: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	store := &messageStore{db: db}
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("连接 SQLite 数据库: %w", err), db.Close())
	}
	if err := os.Chmod(databasePath, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("设置消息数据库权限: %w", err), db.Close())
	}
	if err := store.initialize(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("初始化消息数据库: %w", err), db.Close())
	}
	return store, nil
}

// initialize 创建消息表、查询索引并检查数据库版本
func (store *messageStore) initialize(ctx context.Context) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始数据库初始化事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("读取数据库版本: %w", err)
	}
	if version > databaseSchemaVersion {
		return fmt.Errorf("数据库版本 %d 高于当前支持版本 %d", version, databaseSchemaVersion)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_id TEXT UNIQUE,
			message_id TEXT NOT NULL,
			topic TEXT NOT NULL,
			conversation TEXT NOT NULL,
			actor TEXT NOT NULL,
			direction INTEGER NOT NULL,
			content TEXT NOT NULL,
			created_at_seconds INTEGER NOT NULL,
			created_at_nanos INTEGER NOT NULL CHECK(created_at_nanos >= 0 AND created_at_nanos < 1000000000),
			message BLOB NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS messages_conversation_time
			ON messages(conversation, created_at_seconds, created_at_nanos, id)`,
		`CREATE INDEX IF NOT EXISTS messages_conversation_actor_time
			ON messages(conversation, actor, created_at_seconds, created_at_nanos, id)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("创建消息表或索引: %w", err)
		}
	}
	if version == 0 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
			return fmt.Errorf("写入数据库版本: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交数据库初始化事务: %w", err)
	}
	return nil
}

// recordFromEvent 从任意消息事件提取索引字段和完整消息
func recordFromEvent(event *eventtype.Event) (messageRecord, bool) {
	if event == nil || event.GetMessage() == nil {
		return messageRecord{}, false
	}
	message := event.GetMessage()
	conversation, actor := messageParticipants(message)
	messageTopic := event.GetTopic()
	if messageTopic == "" {
		messageTopic = message.GetType().GetTopic()
	}
	return messageRecord{
		EventID:      event.GetID(),
		MessageID:    strconv.FormatUint(message.GetID(), 10),
		Topic:        messageTopic,
		Conversation: conversation,
		Actor:        actor,
		Direction:    message.GetDirection(),
		Content:      message.GetContent(),
		CreatedAt:    messageTimestamp(message.GetTimestamp(), event.GetTimestamp()),
		Message:      message,
	}, true
}

// messageParticipants 按群聊和消息方向确定会话及实际发言者
func messageParticipants(message *messagetype.Message) (string, string) {
	sender := message.GetSender()
	receiver := message.GetReceiver()
	if sender.GetType() == contacttype.TypeChatroom {
		actor := ""
		if message.GetMember() != nil {
			actor = message.GetMember().GetUsername()
		}
		return sender.GetUsername(), actor
	}
	if receiver.GetType() == contacttype.TypeChatroom {
		return receiver.GetUsername(), sender.GetUsername()
	}
	if message.GetDirection() == messagetype.DirectionOutbound || sender.GetType() == contacttype.TypeSelf {
		return receiver.GetUsername(), sender.GetUsername()
	}
	return sender.GetUsername(), sender.GetUsername()
}

// messageTimestamp 优先使用消息时间，再回退到事件时间或当前时间
func messageTimestamp(messageTime, eventTime *timestamppb.Timestamp) time.Time {
	if messageTime != nil && messageTime.CheckValid() == nil {
		return messageTime.AsTime().UTC()
	}
	if eventTime != nil && eventTime.CheckValid() == nil {
		return eventTime.AsTime().UTC()
	}
	return time.Now().UTC()
}

// Append 将一条完整消息和可筛选字段原子写入 SQLite
func (store *messageStore) Append(ctx context.Context, record messageRecord) error {
	if store == nil || store.db == nil {
		return fmt.Errorf("消息数据库未打开")
	}
	payload, err := proto.Marshal(record.Message)
	if err != nil {
		return fmt.Errorf("编码消息 protobuf: %w", err)
	}
	var eventID any
	if record.EventID != "" {
		eventID = record.EventID
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO messages (
		event_id, message_id, topic, conversation, actor, direction, content,
		created_at_seconds, created_at_nanos, message
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(event_id) DO NOTHING`,
		eventID,
		record.MessageID,
		record.Topic,
		record.Conversation,
		record.Actor,
		int32(record.Direction),
		record.Content,
		record.CreatedAt.Unix(),
		record.CreatedAt.Nanosecond(),
		payload,
	)
	if err != nil {
		return fmt.Errorf("写入消息记录: %w", err)
	}
	return nil
}

// Rankings 按消息数返回会话成员排行
func (store *messageStore) Rankings(ctx context.Context, conversation string, limit int) ([]memberUsage, error) {
	if store == nil || store.db == nil {
		return nil, fmt.Errorf("消息数据库未打开")
	}
	rows, err := store.db.QueryContext(ctx, `SELECT
		current.actor,
		COUNT(*),
		(SELECT latest.created_at_seconds FROM messages AS latest
			WHERE latest.conversation = current.conversation AND latest.actor = current.actor
			ORDER BY latest.created_at_seconds DESC, latest.created_at_nanos DESC, latest.id DESC LIMIT 1),
		(SELECT latest.created_at_nanos FROM messages AS latest
			WHERE latest.conversation = current.conversation AND latest.actor = current.actor
			ORDER BY latest.created_at_seconds DESC, latest.created_at_nanos DESC, latest.id DESC LIMIT 1)
		FROM messages AS current
		WHERE current.conversation = ? AND current.actor <> ''
		GROUP BY current.conversation, current.actor
		ORDER BY COUNT(*) DESC, current.actor ASC
		LIMIT ?`, conversation, limit)
	if err != nil {
		return nil, fmt.Errorf("查询会话成员排行: %w", err)
	}
	defer func() { _ = rows.Close() }()
	usages := make([]memberUsage, 0, limit)
	for rows.Next() {
		var usage memberUsage
		var lastSeconds int64
		var lastNanos int32
		if err := rows.Scan(&usage.Actor, &usage.Count, &lastSeconds, &lastNanos); err != nil {
			return nil, fmt.Errorf("读取会话成员排行: %w", err)
		}
		usage.Last = time.Unix(lastSeconds, int64(lastNanos)).UTC()
		usages = append(usages, usage)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历会话成员排行: %w", err)
	}
	return usages, nil
}

// MemberDetail 返回指定成员的消息数量和首末时间
func (store *messageStore) MemberDetail(ctx context.Context, conversation, actor string) (*memberUsage, error) {
	if store == nil || store.db == nil {
		return nil, fmt.Errorf("消息数据库未打开")
	}
	var usage memberUsage
	var firstSeconds, firstNanos, lastSeconds, lastNanos sql.NullInt64
	err := store.db.QueryRowContext(ctx, `SELECT
		COUNT(*),
		(SELECT earliest.created_at_seconds FROM messages AS earliest
			WHERE earliest.conversation = current.conversation AND earliest.actor = current.actor
			ORDER BY earliest.created_at_seconds ASC, earliest.created_at_nanos ASC, earliest.id ASC LIMIT 1),
		(SELECT earliest.created_at_nanos FROM messages AS earliest
			WHERE earliest.conversation = current.conversation AND earliest.actor = current.actor
			ORDER BY earliest.created_at_seconds ASC, earliest.created_at_nanos ASC, earliest.id ASC LIMIT 1),
		(SELECT latest.created_at_seconds FROM messages AS latest
			WHERE latest.conversation = current.conversation AND latest.actor = current.actor
			ORDER BY latest.created_at_seconds DESC, latest.created_at_nanos DESC, latest.id DESC LIMIT 1),
		(SELECT latest.created_at_nanos FROM messages AS latest
			WHERE latest.conversation = current.conversation AND latest.actor = current.actor
			ORDER BY latest.created_at_seconds DESC, latest.created_at_nanos DESC, latest.id DESC LIMIT 1)
		FROM messages AS current
		WHERE current.conversation = ? AND current.actor = ?`, conversation, actor).
		Scan(&usage.Count, &firstSeconds, &firstNanos, &lastSeconds, &lastNanos)
	if err != nil {
		return nil, fmt.Errorf("查询成员消息详情: %w", err)
	}
	if usage.Count == 0 {
		return nil, nil
	}
	usage.Actor = actor
	usage.First = time.Unix(firstSeconds.Int64, firstNanos.Int64).UTC()
	usage.Last = time.Unix(lastSeconds.Int64, lastNanos.Int64).UTC()
	return &usage, nil
}

// History 返回会话最近的消息并按时间正序排列
func (store *messageStore) History(ctx context.Context, conversation string, limit int) ([]messageRecord, error) {
	if store == nil || store.db == nil {
		return nil, fmt.Errorf("消息数据库未打开")
	}
	rows, err := store.db.QueryContext(ctx, `SELECT
		id, event_id, message_id, topic, conversation, actor, direction, content,
		created_at_seconds, created_at_nanos, message
		FROM messages WHERE conversation = ?
		ORDER BY created_at_seconds DESC, created_at_nanos DESC, id DESC LIMIT ?`, conversation, limit)
	if err != nil {
		return nil, fmt.Errorf("查询消息历史: %w", err)
	}
	defer func() { _ = rows.Close() }()
	records := make([]messageRecord, 0, limit)
	for rows.Next() {
		record, err := scanMessageRecord(rows, true)
		if err != nil {
			return nil, fmt.Errorf("读取消息历史: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历消息历史: %w", err)
	}
	for leftIndex, rightIndex := 0, len(records)-1; leftIndex < rightIndex; leftIndex, rightIndex = leftIndex+1, rightIndex-1 {
		records[leftIndex], records[rightIndex] = records[rightIndex], records[leftIndex]
	}
	return records, nil
}

// QueryPage 按会话、发言者和时间下限读取一页消息
func (store *messageStore) QueryPage(ctx context.Context, query messageQuery, includeMessage bool) ([]messageRecord, error) {
	if store == nil || store.db == nil {
		return nil, fmt.Errorf("消息数据库未打开")
	}
	columns := `id, event_id, message_id, topic, conversation, actor, direction, content,
		created_at_seconds, created_at_nanos`
	if includeMessage {
		columns += `, message`
	}
	sqlQuery := `SELECT ` + columns + ` FROM messages WHERE conversation = ?`
	arguments := []any{query.Conversation}
	if query.Actor != "" {
		sqlQuery += ` AND actor = ?`
		arguments = append(arguments, query.Actor)
	}
	if !query.Since.IsZero() {
		sqlQuery += ` AND (created_at_seconds > ? OR (created_at_seconds = ? AND created_at_nanos >= ?))`
		arguments = append(arguments, query.Since.Unix(), query.Since.Unix(), query.Since.Nanosecond())
	}
	sqlQuery += ` ORDER BY created_at_seconds ASC, created_at_nanos ASC, id ASC LIMIT ? OFFSET ?`
	arguments = append(arguments, query.Limit, query.Offset)
	rows, err := store.db.QueryContext(ctx, sqlQuery, arguments...)
	if err != nil {
		return nil, fmt.Errorf("查询消息记录分页: %w", err)
	}
	defer func() { _ = rows.Close() }()
	records := make([]messageRecord, 0, query.Limit)
	for rows.Next() {
		record, err := scanMessageRecord(rows, includeMessage)
		if err != nil {
			return nil, fmt.Errorf("读取消息记录分页: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历消息记录分页: %w", err)
	}
	return records, nil
}

// scanMessageRecord 从数据库行恢复消息记录
func scanMessageRecord(scanner interface{ Scan(...any) error }, includeMessage bool) (messageRecord, error) {
	var record messageRecord
	var eventID sql.NullString
	var direction int32
	var seconds int64
	var nanos int32
	var payload []byte
	values := []any{
		&record.ID,
		&eventID,
		&record.MessageID,
		&record.Topic,
		&record.Conversation,
		&record.Actor,
		&direction,
		&record.Content,
		&seconds,
		&nanos,
	}
	if includeMessage {
		values = append(values, &payload)
	}
	if err := scanner.Scan(values...); err != nil {
		return messageRecord{}, err
	}
	record.EventID = eventID.String
	record.Direction = messagetype.Direction(direction)
	record.CreatedAt = time.Unix(seconds, int64(nanos)).UTC()
	if includeMessage {
		record.Message = &messagetype.Message{}
		if err := proto.Unmarshal(payload, record.Message); err != nil {
			return messageRecord{}, fmt.Errorf("解码消息 protobuf: %w", err)
		}
	}
	return record, nil
}

// Close 释放 SQLite 数据库连接
func (store *messageStore) Close() error {
	if store == nil || store.db == nil {
		return nil
	}
	if err := store.db.Close(); err != nil {
		return fmt.Errorf("关闭 SQLite 数据库连接: %w", err)
	}
	return nil
}
