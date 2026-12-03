package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/golemwx/sdk/capability"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	// queryMessagesCapabilityName 是兼容旧调用方的历史查询能力名
	queryMessagesCapabilityName = "statistics.query_messages"
	// queryRecordsCapabilityName 是返回完整 protobuf 消息的查询能力名
	queryRecordsCapabilityName = "statistics.query_records"
	// jsonContentType 是能力请求与应答的 JSON 格式标识
	jsonContentType = "application/json"
	// maxQueryLimit 是公开查询契约允许的单次请求条数上限
	maxQueryLimit = 1000
	// maxQueryPageSize 限制单页记录数量，避免无界载荷
	maxQueryPageSize = 200
	// maxQueryCursor 是分页偏移量的安全上限
	maxQueryCursor = int64(1<<63 - 1)
)

// queryRequest 是历史查询能力的 JSON 请求
type queryRequest struct {
	Conversation string    `json:"conversation"`     // 必填会话标识
	Limit        int       `json:"limit"`            // 本次最多返回条数
	Actor        string    `json:"actor,omitempty"`  // 可选发言者标识
	Since        string    `json:"since,omitempty"`  // RFC3339 时间下限
	Cursor       string    `json:"cursor,omitempty"` // 偏移分页游标
	sinceTime    time.Time // 已解析的时间下限
	offset       int64     // 已解析的分页偏移量
}

// queryMessageItem 是旧历史查询能力返回的单条消息
type queryMessageItem struct {
	MessageID    string `json:"message_id"`   // 微信消息编号
	Conversation string `json:"conversation"` // 会话标识
	Actor        string `json:"actor"`        // 发言者标识
	CreatedAt    string `json:"created_at"`   // RFC3339Nano 消息时间
	Text         string `json:"text"`         // 完整消息正文
}

// queryMessagesResponse 是旧历史查询能力的兼容应答
type queryMessagesResponse struct {
	Items      []queryMessageItem `json:"items"`       // 当前页消息
	NextCursor string             `json:"next_cursor"` // 下一页偏移游标
}

// queryRecordItem 是完整记录查询能力返回的单条消息
type queryRecordItem struct {
	EventID      string          `json:"event_id"`     // Frame 事件编号
	MessageID    string          `json:"message_id"`   // 微信消息编号
	Topic        string          `json:"topic"`        // 消息事件主题
	Conversation string          `json:"conversation"` // 会话标识
	Actor        string          `json:"actor"`        // 发言者标识
	CreatedAt    string          `json:"created_at"`   // RFC3339Nano 消息时间
	Message      json.RawMessage `json:"message"`      // 完整 protobuf JSON 消息
}

// queryRecordsResponse 是完整消息记录查询能力的应答
type queryRecordsResponse struct {
	Items      []queryRecordItem `json:"items"`       // 当前页消息
	NextCursor string            `json:"next_cursor"` // 下一页偏移游标
}

// Capabilities 声明兼容历史查询和完整记录查询能力
func (*statisticsPlugin) Capabilities() []*capabilitytype.Spec {
	return []*capabilitytype.Spec{
		{
			Name:        queryMessagesCapabilityName,
			Description: "以 application/json 分页查询会话消息正文，兼容旧版历史查询契约",
		},
		{
			Name:        queryRecordsCapabilityName,
			Description: "以 application/json 分页查询消息索引和完整 protobuf JSON 记录",
		},
	}
}

// OnCapability 根据能力名返回历史消息或完整消息记录
func (instance *statisticsPlugin) OnCapability(ctx context.Context, request *capabilitytype.Request) (*capabilitytype.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.GetName() != queryMessagesCapabilityName && request.GetName() != queryRecordsCapabilityName {
		return nil, status.Error(codes.NotFound, "未知消息统计能力")
	}
	if len(request.GetPayload()) > capability.MaxPayloadBytes {
		return nil, status.Error(codes.ResourceExhausted, "历史查询载荷超过能力上限")
	}
	query, err := decodeQueryRequest(request.GetFormat(), request.GetPayload())
	if err != nil {
		return nil, err
	}
	if instance.store == nil {
		return nil, status.Error(codes.FailedPrecondition, "消息数据库未打开")
	}
	pageSize := min(query.Limit, maxQueryPageSize)
	filter := messageQuery{
		Conversation: query.Conversation,
		Actor:        query.Actor,
		Since:        query.sinceTime,
		Limit:        pageSize + 1,
		Offset:       query.offset,
	}
	includeMessage := request.GetName() == queryRecordsCapabilityName
	records, err := instance.store.QueryPage(ctx, filter, includeMessage)
	if err != nil {
		slog.ErrorContext(ctx, "查询消息记录失败", "conversation", query.Conversation, "error", err)
		return nil, status.Error(codes.Internal, "查询消息记录失败")
	}
	hasMore := len(records) > pageSize
	if hasMore {
		records = records[:pageSize]
	}
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.FormatInt(query.offset+int64(pageSize), 10)
	}
	var payload []byte
	if includeMessage {
		payload, err = marshalRecordResponse(records, nextCursor)
	} else {
		payload, err = marshalMessageResponse(records, nextCursor)
	}
	if err != nil {
		slog.ErrorContext(ctx, "编码消息查询应答失败", "error", err)
		return nil, status.Error(codes.Internal, "编码消息查询应答失败")
	}
	if len(payload) > capability.MaxPayloadBytes {
		return nil, status.Error(codes.ResourceExhausted, "消息查询应答超过能力载荷上限")
	}
	return &capabilitytype.Result{Format: jsonContentType, Payload: payload}, nil
}

// decodeQueryRequest 严格解析分页查询载荷并校验边界
func decodeQueryRequest(format string, payload []byte) (queryRequest, error) {
	if format != jsonContentType || len(payload) == 0 {
		return queryRequest{}, status.Error(codes.InvalidArgument, "历史查询必须提供 application/json 载荷")
	}
	var query queryRequest
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&query); err != nil {
		return queryRequest{}, status.Error(codes.InvalidArgument, "历史查询载荷不符合公开契约")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return queryRequest{}, status.Error(codes.InvalidArgument, "历史查询载荷只能包含一个 JSON 对象")
	}
	if strings.TrimSpace(query.Conversation) == "" || len(query.Conversation) > 256 {
		return queryRequest{}, status.Error(codes.InvalidArgument, "conversation 必须是 1 至 256 字符")
	}
	if len(query.Actor) > 256 {
		return queryRequest{}, status.Error(codes.InvalidArgument, "actor 不能超过 256 字符")
	}
	if query.Limit < 1 || query.Limit > maxQueryLimit {
		return queryRequest{}, status.Error(codes.InvalidArgument, "limit 必须在 1 至 1000 之间")
	}
	if query.Since != "" {
		parsed, err := time.Parse(time.RFC3339, query.Since)
		if err != nil {
			return queryRequest{}, status.Error(codes.InvalidArgument, "since 必须是 RFC3339 时间")
		}
		query.sinceTime = parsed.UTC()
	}
	if query.Cursor != "" {
		offset, err := strconv.ParseInt(query.Cursor, 10, 64)
		if err != nil || offset < 0 || offset > maxQueryCursor-int64(maxQueryPageSize+1) {
			return queryRequest{}, status.Error(codes.InvalidArgument, "cursor 无效")
		}
		query.offset = offset
	}
	return query, nil
}

// marshalMessageResponse 编码旧版消息查询契约
func marshalMessageResponse(records []messageRecord, nextCursor string) ([]byte, error) {
	items := make([]queryMessageItem, 0, len(records))
	for _, record := range records {
		items = append(items, queryMessageItem{
			MessageID:    record.MessageID,
			Conversation: record.Conversation,
			Actor:        record.Actor,
			CreatedAt:    record.CreatedAt.UTC().Format(time.RFC3339Nano),
			Text:         record.Content,
		})
	}
	return json.Marshal(queryMessagesResponse{Items: items, NextCursor: nextCursor})
}

// marshalRecordResponse 编码含有完整 protobuf JSON 的消息记录
func marshalRecordResponse(records []messageRecord, nextCursor string) ([]byte, error) {
	items := make([]queryRecordItem, 0, len(records))
	for _, record := range records {
		messageJSON, err := protojson.Marshal(record.Message)
		if err != nil {
			return nil, fmt.Errorf("编码消息 %s: %w", record.MessageID, err)
		}
		items = append(items, queryRecordItem{
			EventID:      record.EventID,
			MessageID:    record.MessageID,
			Topic:        record.Topic,
			Conversation: record.Conversation,
			Actor:        record.Actor,
			CreatedAt:    record.CreatedAt.UTC().Format(time.RFC3339Nano),
			Message:      messageJSON,
		})
	}
	return json.Marshal(queryRecordsResponse{Items: items, NextCursor: nextCursor})
}
