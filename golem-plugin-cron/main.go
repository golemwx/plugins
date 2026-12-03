package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/sdk/business/contact"
	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/plugin"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	commandtype "github.com/golemwx/sdk/types/command"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
	"github.com/robfig/cron/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	pluginID            = "cron"             // 插件固定标识
	jsonContentType     = "application/json" // 能力请求参数格式
	textContentType     = "text/plain"       // 可直接投递的能力结果格式
	jobExecutionTimeout = 30 * time.Second   // 单个目标的执行超时
)

// cronPlugin 按配置调用跨插件能力，并将文本结果发送到目标会话
type cronPlugin struct {
	Config   *plugin.Config[Config] // 由 SDK 管理的插件配置
	Messages message.Ability        // 发送文本消息的能力
	Contacts contact.Ability        // 查询消息投递目标的能力
	Caller   capability.Ability     // 调用其他插件能力的入口

	mu        sync.Mutex         // 保护当前调度器和执行上下文
	scheduler *cron.Cron         // 当前启用周期的调度器
	cancel    context.CancelFunc // 取消当前启用周期的计划任务
}

// scheduledJob 保存解析后的计划和不可变参数载荷
type scheduledJob struct {
	job      Job           // 当前计划的配置副本
	schedule cron.Schedule // Cron 库解析后的触发规则
	params   []byte        // JSON 编码的能力参数
}

// Commands 声明 /cron 命令树
type Commands struct {
	Cron cronCommands `cmd:"" name:"cron" help:"管理定时任务"` // 定时任务命令
}

// cronCommands 声明计划增删查改入口
type cronCommands struct {
	Add    addCommand    `cmd:"" name:"add" scope:"owner" help:"新增计划"`    // 新增计划
	Edit   editCommand   `cmd:"" name:"edit" scope:"owner" help:"修改计划"`   // 修改计划
	Remove removeCommand `cmd:"" name:"remove" scope:"owner" help:"删除计划"` // 删除计划
	List   listCommand   `cmd:"" name:"list" help:"列出计划"`                 // 查询计划
}

// addCommand 保存新增计划所需参数
type addCommand struct {
	Name       string   `arg:"" name:"name" help:"计划名称" validate:"required,min=1,max=64"`                                                // 计划名称
	Schedule   string   `arg:"" name:"schedule" help:"五字段 Cron 表达式或 @descriptor" validate:"required,cron"`                               // Cron 表达式
	Capability string   `short:"c" name:"capability" required:"" help:"要调用的跨插件能力名" validate:"required,max=128"`                          // 能力名
	Target     []string `short:"t" name:"target" required:"" help:"结果投递目标，可重复指定" validate:"required,min=1,max=16,dive,required,max=256"` // 投递目标
	Params     string   `short:"p" name:"params" help:"能力参数 JSON 对象"`                                                                    // 能力参数
}

// editCommand 保存计划修改参数，未提供的字段保持不变
type editCommand struct {
	Name       string   `arg:"" name:"name" help:"计划名称" validate:"required,min=1,max=64"`                                     // 计划名称
	Schedule   *string  `short:"s" name:"schedule" help:"新的 Cron 表达式" validate:"omitempty,cron"`                              // 新 Cron 表达式
	Capability *string  `short:"c" name:"capability" help:"新的跨插件能力名" validate:"omitempty,max=128"`                            // 新能力名
	Target     []string `short:"t" name:"target" help:"替换目标列表，可重复指定" validate:"omitempty,min=1,max=16,dive,required,max=256"` // 新投递目标
	Params     *string  `short:"p" name:"params" help:"新的能力参数 JSON 对象"`                                                       // 新能力参数
}

// removeCommand 保存待删除计划名称
type removeCommand struct {
	Name string `arg:"" name:"name" help:"计划名称" validate:"required,min=1,max=64"` // 计划名称
}

// listCommand 不需要额外参数
type listCommand struct{}

// newCronPlugin 构造带默认配置的定时任务插件
func newCronPlugin() (*cronPlugin, error) {
	config, err := plugin.NewConfig(DefaultConfig())
	if err != nil {
		return nil, err
	}
	return &cronPlugin{Config: config}, nil
}

// Metadata 返回插件固定元数据
func (*cronPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          pluginID,
		Name:        "定时任务",
		Description: "按 Cron 计划调用其他插件能力并发送文本结果",
		Priority:    100,
	}
}

// Commands 返回 SDK 自动解析的命令声明
func (*cronPlugin) Commands() any {
	return &Commands{}
}

// OnEnable 根据当前配置启动调度器
func (instance *cronPlugin) OnEnable(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	plan, location, err := buildPlan(instance.Config.Snapshot)
	if err != nil {
		return err
	}
	if len(plan) == 0 {
		return nil
	}

	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.scheduler != nil {
		return status.Error(codes.FailedPrecondition, "定时任务调度器已经启动")
	}
	period, cancel := context.WithCancel(ctx)
	scheduler := cron.New(
		cron.WithLocation(location),
		cron.WithChain(
			cron.Recover(cronLogger{}),
			cron.SkipIfStillRunning(cronLogger{}),
		),
	)
	for _, entry := range plan {
		entry := entry
		scheduler.Schedule(entry.schedule, cron.FuncJob(func() { instance.execute(period, entry) }))
	}
	instance.scheduler = scheduler
	instance.cancel = cancel
	scheduler.Start()
	return nil
}

// OnDisable 停止调度器并等待所有计划执行结束
func (instance *cronPlugin) OnDisable(ctx context.Context) error {
	instance.mu.Lock()
	scheduler, cancel := instance.scheduler, instance.cancel
	instance.mu.Unlock()
	if scheduler == nil {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	select {
	case <-scheduler.Stop().Done():
		instance.mu.Lock()
		if instance.scheduler == scheduler {
			instance.scheduler = nil
			instance.cancel = nil
		}
		instance.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildPlan 将配置转换为尚未启动的运行计划
func buildPlan(config Config) ([]scheduledJob, *time.Location, error) {
	location, err := time.LoadLocation(config.Timezone)
	if err != nil {
		return nil, nil, fmt.Errorf("加载时区 %q 失败: %w", config.Timezone, err)
	}
	plan := make([]scheduledJob, 0, len(config.Jobs))
	for _, job := range config.Jobs {
		schedule, err := cronParser.Parse(job.Schedule)
		if err != nil {
			return nil, nil, fmt.Errorf("计划 %q 的 Cron 表达式无效: %w", job.Name, err)
		}
		params := []byte(strings.TrimSpace(job.Params))
		if len(params) == 0 {
			params = []byte("{}")
		}
		plan = append(plan, scheduledJob{job: job, schedule: schedule, params: params})
	}
	return plan, location, nil
}

// execute 按顺序处理单个计划的所有投递目标
func (instance *cronPlugin) execute(ctx context.Context, entry scheduledJob) {
	for _, target := range entry.job.Targets {
		if ctx.Err() != nil {
			return
		}
		instance.executeTarget(ctx, entry, target)
	}
}

// executeTarget 调用一次跨插件能力并把文本结果发送到目标会话
func (instance *cronPlugin) executeTarget(ctx context.Context, entry scheduledJob, target string) {
	callContext, cancel := context.WithTimeout(ctx, jobExecutionTimeout)
	defer cancel()
	if instance.Contacts == nil || instance.Caller == nil || instance.Messages == nil {
		slog.ErrorContext(callContext, "定时计划缺少宿主能力", "job", entry.job.Name)
		return
	}

	found, err := instance.Contacts.Get(callContext, target)
	if err != nil {
		slog.ErrorContext(callContext, "定时计划目标查询失败", "job", entry.job.Name, "error", err)
		return
	}
	if found == nil || found.GetUsername() == "" {
		slog.ErrorContext(callContext, "定时计划目标不存在", "job", entry.job.Name)
		return
	}
	result, err := instance.Caller.Call(callContext, &capabilitytype.Request{
		Name:    entry.job.Capability,
		Format:  jsonContentType,
		Payload: entry.params,
	})
	if err != nil {
		slog.ErrorContext(callContext, "定时计划能力调用失败", "job", entry.job.Name, "capability", entry.job.Capability, "error", err)
		return
	}
	text, reason := resultText(result)
	if reason != "" {
		slog.ErrorContext(callContext, "定时计划能力结果无法投递", "job", entry.job.Name, "reason", reason)
		return
	}
	if text == "" {
		slog.InfoContext(callContext, "定时计划能力结果为空", "job", entry.job.Name)
		return
	}
	if err := instance.sendText(callContext, found.GetUsername(), text); err != nil {
		slog.ErrorContext(callContext, "定时计划消息发送失败", "job", entry.job.Name, "error", err)
		return
	}
	slog.InfoContext(callContext, "定时计划执行完成", "job", entry.job.Name, "target", found.GetUsername())
}

// resultText 按约定将文本或 JSON 能力结果转换为消息正文
func resultText(result *capabilitytype.Result) (string, string) {
	if result == nil {
		return "", "能力没有返回结果"
	}
	if len(result.GetPayload()) == 0 {
		return "", ""
	}
	switch result.GetFormat() {
	case textContentType, jsonContentType:
		return string(result.GetPayload()), ""
	default:
		return "", "不支持的结果格式 " + result.GetFormat()
	}
}

// sendText 通过注入的消息能力向联系人发送文本
func (instance *cronPlugin) sendText(ctx context.Context, target, content string) error {
	if instance.Messages == nil {
		return status.Error(codes.FailedPrecondition, "消息发送能力未注入")
	}
	if target == "" {
		return status.Error(codes.InvalidArgument, "消息目标不能为空")
	}
	_, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type:     &message.TypeText,
		Receiver: &contacttype.Contact{Username: target},
		Data:     &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	})
	return err
}

// reply 将命令执行结果发送回命令来源会话
func (instance *cronPlugin) reply(ctx context.Context, invocation *commandtype.Invocation, content string) error {
	if invocation == nil {
		return status.Error(codes.InvalidArgument, "命令调用不能为空")
	}
	target := conversationTarget(invocation.GetMessage())
	if target == "" {
		return status.Error(codes.InvalidArgument, "命令来源缺少会话联系人")
	}
	return instance.sendText(ctx, target, content)
}

// conversationTarget 根据消息方向取得命令所属会话
func conversationTarget(source *messagetype.Message) string {
	if source == nil {
		return ""
	}
	if source.GetDirection() == messagetype.DirectionOutbound {
		return source.GetReceiver().GetUsername()
	}
	return source.GetSender().GetUsername()
}

// decodeParams 解析命令提供的 JSON 对象参数
func decodeParams(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "{}", nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var params map[string]json.RawMessage
	if err := decoder.Decode(&params); err != nil || params == nil {
		return "", status.Error(codes.InvalidArgument, "能力参数必须是 JSON 对象")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return "", status.Error(codes.InvalidArgument, "能力参数必须是单个 JSON 对象")
	}
	if len(raw) > maxParamsBytes {
		return "", status.Error(codes.InvalidArgument, "能力参数超过大小上限")
	}
	return strings.TrimSpace(raw), nil
}

// renderJobs 格式化当前计划列表
func renderJobs(config Config) string {
	if len(config.Jobs) == 0 {
		return "暂无定时计划"
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "定时计划（时区 %s）：", config.Timezone)
	for _, job := range config.Jobs {
		fmt.Fprintf(&builder, "\n- %s %s → %s → %s", job.Name, job.Schedule, job.Capability, strings.Join(job.Targets, "、"))
	}
	return builder.String()
}

// jobIndex 返回指定名称的计划下标
func jobIndex(jobs []Job, name string) int {
	return slices.IndexFunc(jobs, func(job Job) bool { return job.Name == name })
}

// addJob 向候选配置添加唯一计划
func addJob(config *Config, job Job) error {
	if config == nil {
		return status.Error(codes.InvalidArgument, "定时任务配置不能为空")
	}
	if jobIndex(config.Jobs, job.Name) >= 0 {
		return status.Error(codes.AlreadyExists, "计划已存在")
	}
	job.Targets = slices.Clone(job.Targets)
	config.Jobs = append(config.Jobs, job)
	return nil
}

// editJob 更新指定计划并保留未修改字段
func editJob(config *Config, name string, update func(*Job)) error {
	if config == nil {
		return status.Error(codes.InvalidArgument, "定时任务配置不能为空")
	}
	index := jobIndex(config.Jobs, name)
	if index < 0 {
		return status.Error(codes.NotFound, "计划不存在")
	}
	update(&config.Jobs[index])
	return nil
}

// removeJob 从候选配置删除指定计划
func removeJob(config *Config, name string) error {
	if config == nil {
		return status.Error(codes.InvalidArgument, "定时任务配置不能为空")
	}
	index := jobIndex(config.Jobs, name)
	if index < 0 {
		return status.Error(codes.NotFound, "计划不存在")
	}
	config.Jobs = slices.Delete(config.Jobs, index, index+1)
	return nil
}

// Run 新增计划并提交 SDK 管理的业务配置
func (command *addCommand) Run(ctx context.Context, instance *cronPlugin, invocation *commandtype.Invocation) error {
	params, err := decodeParams(command.Params)
	if err != nil {
		return err
	}
	err = instance.Config.Update(ctx, func(next *Config) error {
		return addJob(next, Job{
			Name: command.Name, Schedule: command.Schedule, Capability: command.Capability,
			Params: params, Targets: command.Target,
		})
	})
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation, "计划 "+command.Name+" 已新增")
}

// Run 修改计划并保留未提供的原配置
func (command *editCommand) Run(ctx context.Context, instance *cronPlugin, invocation *commandtype.Invocation) error {
	var params string
	if command.Params != nil {
		var err error
		params, err = decodeParams(*command.Params)
		if err != nil {
			return err
		}
	}
	err := instance.Config.Update(ctx, func(next *Config) error {
		return editJob(next, command.Name, func(job *Job) {
			if command.Schedule != nil {
				job.Schedule = *command.Schedule
			}
			if command.Capability != nil {
				job.Capability = *command.Capability
			}
			if command.Target != nil {
				job.Targets = slices.Clone(command.Target)
			}
			if command.Params != nil {
				job.Params = params
			}
		})
	})
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation, "计划 "+command.Name+" 已更新")
}

// Run 删除指定计划并提交 SDK 管理的业务配置
func (command *removeCommand) Run(ctx context.Context, instance *cronPlugin, invocation *commandtype.Invocation) error {
	err := instance.Config.Update(ctx, func(next *Config) error {
		return removeJob(next, command.Name)
	})
	if err != nil {
		return err
	}
	return instance.reply(ctx, invocation, "计划 "+command.Name+" 已删除")
}

// Run 向命令来源会话发送计划清单
func (listCommand) Run(ctx context.Context, instance *cronPlugin, invocation *commandtype.Invocation) error {
	return instance.reply(ctx, invocation, renderJobs(instance.Config.Snapshot))
}

// cronLogger 将 cron 库日志转发到标准结构化日志
type cronLogger struct{}

// Info 记录 cron 库普通日志
func (cronLogger) Info(message string, keyValues ...any) {
	slog.Info(message, keyValues...)
}

// Error 记录 cron 库错误日志
func (cronLogger) Error(err error, message string, keyValues ...any) {
	slog.Error(message, append(keyValues, "error", err)...)
}

// main 启动定时任务插件
func main() {
	instance, err := newCronPlugin()
	if err != nil {
		slog.Error("定时任务插件初始化失败", "error", err)
		os.Exit(1)
	}
	if err := plugin.Serve(instance); err != nil {
		slog.Error("定时任务插件启动失败", "error", err)
		os.Exit(1)
	}
}
