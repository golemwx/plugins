package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/golemwx/sdk/topic"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// newCapabilityTestPlugin 创建带临时 SQLite 数据库的能力测试实例
func newCapabilityTestPlugin(test *testing.T) *statisticsPlugin {
	test.Helper()
	store := openTestStore(test, test.TempDir())
	return &statisticsPlugin{store: store}
}

// callQueryCapability 编码 JSON 并调用消息查询能力
func callQueryCapability(test *testing.T, instance *statisticsPlugin, name string, payload any) (*capabilitytype.Result, error) {
	test.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		test.Fatalf("json.Marshal() error = %v", err)
	}
	return instance.OnCapability(context.Background(), &capabilitytype.Request{
		Name:    name,
		Format:  jsonContentType,
		Payload: encoded,
	})
}

// TestCapabilitiesDeclareBothQueryContracts 验证旧版及完整记录能力均已声明
func TestCapabilitiesDeclareBothQueryContracts(test *testing.T) {
	capabilities := (&statisticsPlugin{}).Capabilities()
	if len(capabilities) != 2 {
		test.Fatalf("能力数量 = %d, want 2", len(capabilities))
	}
	if capabilities[0].GetName() != queryMessagesCapabilityName || capabilities[1].GetName() != queryRecordsCapabilityName {
		test.Fatalf("能力声明 = %+v", capabilities)
	}
}

// TestQueryMessagesCapabilityPaginatesAndFilters 验证兼容能力的分页、成员和时间筛选
func TestQueryMessagesCapabilityPaginatesAndFilters(test *testing.T) {
	instance := newCapabilityTestPlugin(test)
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, event := range []*eventtype.Event{
		textEvent("evt-a1", "room@chatroom", "alice", "第一条", base),
		textEvent("evt-b1", "room@chatroom", "bob", "第二条", base.Add(time.Minute)),
		textEvent("evt-a2", "room@chatroom", "alice", "第三条", base.Add(2*time.Minute)),
		textEvent("evt-other", "elsewhere@chatroom", "alice", "其他会话", base.Add(3*time.Minute)),
	} {
		instance.OnObserve(context.Background(), event)
	}

	result, err := callQueryCapability(test, instance, queryMessagesCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        1,
	})
	if err != nil {
		test.Fatalf("OnCapability() error = %v", err)
	}
	if result.GetFormat() != jsonContentType {
		test.Fatalf("结果格式 = %q", result.GetFormat())
	}
	var firstPage queryMessagesResponse
	if err := json.Unmarshal(result.GetPayload(), &firstPage); err != nil {
		test.Fatalf("解析第一页: %v", err)
	}
	if len(firstPage.Items) != 1 || firstPage.Items[0].MessageID == "" || firstPage.Items[0].Text != "第一条" {
		test.Fatalf("第一页 = %+v", firstPage)
	}
	if firstPage.NextCursor != "1" || firstPage.Items[0].Actor != "alice" {
		test.Fatalf("第一页游标或成员字段无效: %+v", firstPage)
	}

	result, err = callQueryCapability(test, instance, queryMessagesCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        10,
		"cursor":       firstPage.NextCursor,
	})
	if err != nil {
		test.Fatalf("第二页 OnCapability() error = %v", err)
	}
	var secondPage queryMessagesResponse
	if err := json.Unmarshal(result.GetPayload(), &secondPage); err != nil {
		test.Fatalf("解析第二页: %v", err)
	}
	if len(secondPage.Items) != 2 || secondPage.Items[0].Text != "第二条" || secondPage.Items[1].Text != "第三条" || secondPage.NextCursor != "" {
		test.Fatalf("第二页 = %+v", secondPage)
	}

	result, err = callQueryCapability(test, instance, queryMessagesCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        10,
		"actor":        "alice",
		"since":        base.Add(90 * time.Second).Format(time.RFC3339),
	})
	if err != nil {
		test.Fatalf("筛选查询 OnCapability() error = %v", err)
	}
	var filtered queryMessagesResponse
	if err := json.Unmarshal(result.GetPayload(), &filtered); err != nil {
		test.Fatalf("解析筛选结果: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].Text != "第三条" {
		test.Fatalf("筛选结果 = %+v", filtered)
	}
}

// TestQueryRecordsCapabilityReturnsFullMessage 验证完整记录能力返回可解码的 protobuf JSON
func TestQueryRecordsCapabilityReturnsFullMessage(test *testing.T) {
	instance := newCapabilityTestPlugin(test)
	at := time.Date(2026, 11, 29, 12, 0, 0, 123456789, time.UTC)
	event := textEvent("evt-full", "room@chatroom", "alice", "完整消息", at)
	event.GetMessage().Raw = "原始协议数据"
	instance.OnObserve(context.Background(), event)

	result, err := callQueryCapability(test, instance, queryRecordsCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        10,
	})
	if err != nil {
		test.Fatalf("OnCapability() error = %v", err)
	}
	var response queryRecordsResponse
	if err := json.Unmarshal(result.GetPayload(), &response); err != nil {
		test.Fatalf("解析完整记录结果: %v", err)
	}
	if len(response.Items) != 1 || response.Items[0].EventID != "evt-full" || response.Items[0].Topic != topic.MessageText {
		test.Fatalf("完整记录索引字段 = %+v", response)
	}
	var restored messagetype.Message
	if err := protojson.Unmarshal(response.Items[0].Message, &restored); err != nil {
		test.Fatalf("解码完整消息: %v", err)
	}
	if !proto.Equal(&restored, event.GetMessage()) {
		test.Fatalf("完整消息 = %v, want %v", &restored, event.GetMessage())
	}
}

// TestQueryCapabilityRejectsInvalidRequests 验证查询接口拒绝格式错误或越界参数
func TestQueryCapabilityRejectsInvalidRequests(test *testing.T) {
	instance := newCapabilityTestPlugin(test)
	tests := []struct {
		name    string                  // 用例名称
		request *capabilitytype.Request // 请求载荷
	}{
		{
			name: "未知能力",
			request: &capabilitytype.Request{
				Name: "statistics.unknown", Format: jsonContentType, Payload: []byte(`{}`),
			},
		},
		{
			name: "错误格式",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: "text/plain", Payload: []byte(`{}`),
			},
		},
		{
			name: "空载荷",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
			},
		},
		{
			name: "未知字段",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
				Payload: []byte(`{"conversation":"room@chatroom","limit":1,"extra":true}`),
			},
		},
		{
			name: "多余 JSON",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
				Payload: []byte(`{"conversation":"room@chatroom","limit":1} {}`),
			},
		},
		{
			name: "缺少会话",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType, Payload: []byte(`{"limit":1}`),
			},
		},
		{
			name: "越界条数",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
				Payload: []byte(`{"conversation":"room@chatroom","limit":1001}`),
			},
		},
		{
			name: "无效时间",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
				Payload: []byte(`{"conversation":"room@chatroom","limit":1,"since":"yesterday"}`),
			},
		},
		{
			name: "负游标",
			request: &capabilitytype.Request{
				Name: queryMessagesCapabilityName, Format: jsonContentType,
				Payload: []byte(`{"conversation":"room@chatroom","limit":1,"cursor":"-1"}`),
			},
		},
	}
	for _, testCase := range tests {
		test.Run(testCase.name, func(subtest *testing.T) {
			_, err := instance.OnCapability(context.Background(), testCase.request)
			if err == nil {
				subtest.Fatal("无效请求被接受")
			}
			if testCase.name == "未知能力" && status.Code(err) != codes.NotFound {
				subtest.Fatalf("未知能力错误码 = %s, want %s", status.Code(err), codes.NotFound)
			}
			if testCase.name != "未知能力" && status.Code(err) != codes.InvalidArgument {
				subtest.Fatalf("无效请求错误码 = %s, want %s", status.Code(err), codes.InvalidArgument)
			}
		})
	}
}

// TestQueryCapabilityReturnsEmptyPage 验证空数据库返回可解析的空页
func TestQueryCapabilityReturnsEmptyPage(test *testing.T) {
	instance := newCapabilityTestPlugin(test)
	result, err := callQueryCapability(test, instance, queryMessagesCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        10,
	})
	if err != nil {
		test.Fatalf("OnCapability() error = %v", err)
	}
	var response queryMessagesResponse
	if err := json.Unmarshal(result.GetPayload(), &response); err != nil {
		test.Fatalf("解析空结果: %v", err)
	}
	if len(response.Items) != 0 || response.NextCursor != "" {
		test.Fatalf("空页 = %+v", response)
	}
}

// TestQueryCapabilityWithoutStoreFailsPrecondition 验证未加载数据库时能力明确失败
func TestQueryCapabilityWithoutStoreFailsPrecondition(test *testing.T) {
	instance := &statisticsPlugin{}
	_, err := callQueryCapability(test, instance, queryMessagesCapabilityName, map[string]any{
		"conversation": "room@chatroom",
		"limit":        10,
	})
	if status.Code(err) != codes.FailedPrecondition {
		test.Fatalf("错误码 = %s, want %s", status.Code(err), codes.FailedPrecondition)
	}
}
