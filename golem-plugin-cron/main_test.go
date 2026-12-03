package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golemwx/sdk/business/contact"
	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/capability"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// contactStub 替换联系人查询能力
type contactStub struct {
	contact.Ability
	found *contacttype.Contact // 查询返回的联系人
	key   string               // 最近一次查询键
	err   error                // 查询错误
}

// Get 记录目标选择器并返回测试联系人
func (stub *contactStub) Get(_ context.Context, key string) (*contacttype.Contact, error) {
	stub.key = key
	return stub.found, stub.err
}

// capabilityStub 替换跨插件能力调用
type capabilityStub struct {
	capability.Ability
	request *capabilitytype.Request // 最近一次能力请求
	result  *capabilitytype.Result  // 能力调用结果
	err     error                   // 能力调用错误
}

// Call 保存能力请求并返回预设结果
func (stub *capabilityStub) Call(_ context.Context, request *capabilitytype.Request) (*capabilitytype.Result, error) {
	stub.request = request
	return stub.result, stub.err
}

// messageStub 记录插件发送的消息
type messageStub struct {
	message.Ability
	sent chan *messagetype.Message // 已发送消息
}

// Send 保存消息并返回空回执
func (stub *messageStub) Send(ctx context.Context, outgoing *messagetype.Message) (*messagetype.Receipt, error) {
	select {
	case stub.sent <- outgoing:
		return &messagetype.Receipt{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Revoke 提供消息撤回接口的测试实现
func (*messageStub) Revoke(context.Context, string, uint64) error {
	return nil
}

// TestConfigValidate 验证计划字段、表达式和唯一性
func TestConfigValidate(test *testing.T) {
	tests := []struct {
		name   string // 用例名称
		config Config // 待校验配置
		valid  bool   // 是否预期有效
	}{
		{
			name: "有效配置",
			config: Config{Timezone: defaultTimezone, Jobs: []Job{{
				Name: "daily_digest", Schedule: "0 8 * * *", Capability: "hello", Targets: []string{"alice"},
			}}},
			valid: true,
		},
		{
			name: "无效表达式",
			config: Config{Timezone: defaultTimezone, Jobs: []Job{{
				Name: "invalid", Schedule: "not-cron", Capability: "hello", Targets: []string{"alice"},
			}}},
		},
		{
			name: "重复计划名",
			config: Config{Timezone: defaultTimezone, Jobs: []Job{
				{Name: "duplicate", Schedule: "@every 1h", Capability: "hello", Targets: []string{"alice"}},
				{Name: "duplicate", Schedule: "@every 2h", Capability: "hello", Targets: []string{"alice"}},
			}},
		},
		{
			name: "非法计划名",
			config: Config{Timezone: defaultTimezone, Jobs: []Job{{
				Name: "bad/name", Schedule: "@every 1h", Capability: "hello", Targets: []string{"alice"},
			}}},
		},
	}

	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			err := testCase.config.Validate()
			if testCase.valid && err != nil {
				test.Fatalf("Validate() error = %v", err)
			}
			if !testCase.valid && err == nil {
				test.Fatal("Validate() 应拒绝无效配置")
			}
		})
	}
}

// TestJobCRUD 验证候选配置计划的新增、修改和删除
func TestJobCRUD(test *testing.T) {
	config := &Config{Timezone: defaultTimezone, Jobs: []Job{}}
	job := Job{Name: "daily", Schedule: "0 8 * * *", Capability: "hello", Targets: []string{"alice"}}
	if err := addJob(config, job); err != nil {
		test.Fatalf("addJob() error = %v", err)
	}
	if err := addJob(config, job); status.Code(err) != codes.AlreadyExists {
		test.Fatalf("重复新增错误码 = %s, want %s", status.Code(err), codes.AlreadyExists)
	}
	if err := editJob(config, "daily", func(job *Job) {
		job.Schedule = "@every 1h"
		job.Params = `{"limit":10}`
	}); err != nil {
		test.Fatalf("editJob() error = %v", err)
	}
	if config.Jobs[0].Schedule != "@every 1h" || config.Jobs[0].Params != `{"limit":10}` {
		test.Fatalf("修改后的计划无效: %+v", config.Jobs[0])
	}
	if err := removeJob(config, "daily"); err != nil {
		test.Fatalf("removeJob() error = %v", err)
	}
	if len(config.Jobs) != 0 {
		test.Fatalf("删除后计划数 = %d, want 0", len(config.Jobs))
	}
	if err := removeJob(config, "missing"); status.Code(err) != codes.NotFound {
		test.Fatalf("删除不存在计划错误码 = %s, want %s", status.Code(err), codes.NotFound)
	}
}

// TestDecodeParams 验证命令参数必须是唯一 JSON 对象
func TestDecodeParams(test *testing.T) {
	tests := []struct {
		name  string // 用例名称
		input string // 输入参数
		valid bool   // 是否预期有效
	}{
		{name: "省略参数", valid: true},
		{name: "对象参数", input: `{"limit":10}`, valid: true},
		{name: "数组不是对象", input: `[1,2]`},
		{name: "null 不是对象", input: `null`},
		{name: "拒绝尾随 JSON", input: `{} {}`},
	}

	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			params, err := decodeParams(testCase.input)
			if testCase.valid && err != nil {
				test.Fatalf("decodeParams() error = %v", err)
			}
			if !testCase.valid && err == nil {
				test.Fatal("decodeParams() 应拒绝无效参数")
			}
			if testCase.name == "省略参数" && params != "{}" {
				test.Fatalf("省略参数 = %q, want {}", params)
			}
		})
	}
}

// TestResultText 验证可投递格式以及空结果处理
func TestResultText(test *testing.T) {
	tests := []struct {
		name   string                 // 用例名称
		result *capabilitytype.Result // 能力返回值
		text   string                 // 预期正文
		reason string                 // 预期拒绝原因
	}{
		{name: "文本", result: &capabilitytype.Result{Format: textContentType, Payload: []byte("hello")}, text: "hello"},
		{name: "JSON", result: &capabilitytype.Result{Format: jsonContentType, Payload: []byte(`{"ok":true}`)}, text: `{"ok":true}`},
		{name: "空载荷", result: &capabilitytype.Result{Format: textContentType}},
		{name: "不支持的格式", result: &capabilitytype.Result{Format: "image/png", Payload: []byte("data")}, reason: "不支持的结果格式 image/png"},
		{name: "空结果", reason: "能力没有返回结果"},
	}

	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			text, reason := resultText(testCase.result)
			if text != testCase.text || reason != testCase.reason {
				test.Fatalf("resultText() = (%q, %q), want (%q, %q)", text, reason, testCase.text, testCase.reason)
			}
		})
	}
}

// TestExecuteTargetCallsCapabilityAndSendsResult 验证能力调用结果会被发送到解析后的目标
func TestExecuteTargetCallsCapabilityAndSendsResult(test *testing.T) {
	contacts := &contactStub{found: &contacttype.Contact{Username: "alice-id"}}
	caller := &capabilityStub{result: &capabilitytype.Result{Format: textContentType, Payload: []byte("daily report")}}
	messages := &messageStub{sent: make(chan *messagetype.Message, 1)}
	instance := &cronPlugin{Contacts: contacts, Caller: caller, Messages: messages}
	entry := scheduledJob{
		job:    Job{Name: "digest", Capability: "statistics.query", Targets: []string{"remark::测试群"}},
		params: []byte(`{"limit":10}`),
	}

	instance.executeTarget(context.Background(), entry, entry.job.Targets[0])
	if contacts.key != "remark::测试群" {
		test.Fatalf("联系人查询键 = %q", contacts.key)
	}
	if caller.request.GetName() != entry.job.Capability || caller.request.GetFormat() != jsonContentType || string(caller.request.GetPayload()) != string(entry.params) {
		test.Fatalf("能力请求无效: %v", caller.request)
	}
	select {
	case sent := <-messages.sent:
		if sent.GetReceiver().GetUsername() != "alice-id" || sent.GetText().GetContent() != "daily report" {
			test.Fatalf("发送消息无效: %v", sent)
		}
	default:
		test.Fatal("没有发送能力结果")
	}
}

// TestExecuteTargetStopsOnLookupFailure 验证联系人查询失败时不调用能力或发送消息
func TestExecuteTargetStopsOnLookupFailure(test *testing.T) {
	contacts := &contactStub{err: errors.New("contact unavailable")}
	caller := &capabilityStub{}
	messages := &messageStub{sent: make(chan *messagetype.Message, 1)}
	instance := &cronPlugin{Contacts: contacts, Caller: caller, Messages: messages}
	instance.executeTarget(context.Background(), scheduledJob{job: Job{Name: "digest"}}, "alice")
	if caller.request != nil {
		test.Fatal("联系人查询失败后不应调用能力")
	}
	if len(messages.sent) != 0 {
		test.Fatal("联系人查询失败后不应发送消息")
	}
}

// TestOnEnableAndDisable 验证启用期计划会执行且停用后完成排空
func TestOnEnableAndDisable(test *testing.T) {
	instance, err := newCronPlugin()
	if err != nil {
		test.Fatal(err)
	}
	instance.Config.Snapshot = Config{Timezone: defaultTimezone, Jobs: []Job{{
		Name: "tick", Schedule: "@every 10ms", Capability: "hello", Targets: []string{"alice"},
	}}}
	instance.Contacts = &contactStub{found: &contacttype.Contact{Username: "alice"}}
	instance.Caller = &capabilityStub{result: &capabilitytype.Result{Format: textContentType, Payload: []byte("tick")}}
	instance.Messages = &messageStub{sent: make(chan *messagetype.Message, 4)}
	if err := instance.OnEnable(context.Background()); err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := instance.OnDisable(ctx); err != nil {
			test.Errorf("清理调度器失败: %v", err)
		}
	})
	select {
	case <-instance.Messages.(*messageStub).sent:
	case <-time.After(3 * time.Second):
		test.Fatal("定时计划未在期限内执行")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := instance.OnDisable(ctx); err != nil {
		test.Fatalf("OnDisable() error = %v", err)
	}
	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.scheduler != nil || instance.cancel != nil {
		test.Fatal("停用后调度器状态未清理")
	}
}

// TestConversationTargetUsesMessageDirection 验证命令回复使用正确会话标识
func TestConversationTargetUsesMessageDirection(test *testing.T) {
	if got := conversationTarget(&messagetype.Message{
		Direction: messagetype.DirectionOutbound,
		Receiver:  &contacttype.Contact{Username: "room"},
	}); got != "room" {
		test.Fatalf("出站命令目标 = %q, want room", got)
	}
	if got := conversationTarget(&messagetype.Message{
		Direction: messagetype.DirectionInbound,
		Sender:    &contacttype.Contact{Username: "alice"},
	}); got != "alice" {
		test.Fatalf("入站命令目标 = %q, want alice", got)
	}
	if got := conversationTarget(nil); got != "" {
		test.Fatalf("空消息目标 = %q, want empty", got)
	}
}
