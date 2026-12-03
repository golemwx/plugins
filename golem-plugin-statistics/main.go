package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	eventtype "github.com/golemwx/sdk/types/event"
	plugintype "github.com/golemwx/sdk/types/plugin"
)

const (
	// pluginID 是插件固定标识
	pluginID = "statistics"
)

// statisticsPlugin 观察并持久化消息，向其他插件提供历史查询能力
type statisticsPlugin struct {
	Messages message.Ability // 命令回复使用的消息发送能力
	store    *messageStore   // 插件独占的 SQLite 消息存储
}

var (
	_ plugin.Plugin             = (*statisticsPlugin)(nil)
	_ plugin.Subscriber         = (*statisticsPlugin)(nil)
	_ plugin.Observer           = (*statisticsPlugin)(nil)
	_ plugin.CommandProvider    = (*statisticsPlugin)(nil)
	_ plugin.CapabilityProvider = (*statisticsPlugin)(nil)
)

// Metadata 返回插件元数据
func (*statisticsPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          pluginID,
		Name:        "消息统计",
		Description: "观察并保存消息，提供排行、详情和跨插件历史查询",
		Priority:    100,
	}
}

// Subscriptions 订阅所有消息主题的观察者投递
func (*statisticsPlugin) Subscriptions() []*plugintype.Subscription {
	return []*plugintype.Subscription{{
		Topic: topic.MessageAll,
		Mode:  plugintype.SubscribeModeObserver,
	}}
}

// Commands 返回消息统计命令树
func (*statisticsPlugin) Commands() any {
	return &commands{}
}

// OnLoad 打开插件自己的 SQLite 数据库
func (instance *statisticsPlugin) OnLoad(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if instance.store != nil {
		return fmt.Errorf("消息数据库已经打开")
	}
	dataDir, err := resolveDataDirectory()
	if err != nil {
		return fmt.Errorf("解析消息数据目录: %w", err)
	}
	store, err := openMessageStore(ctx, dataDir)
	if err != nil {
		return fmt.Errorf("打开消息数据库: %w", err)
	}
	instance.store = store
	return nil
}

// OnUnload 关闭 SQLite 连接并保留已保存的消息
func (instance *statisticsPlugin) OnUnload(context.Context) error {
	if instance.store == nil {
		return nil
	}
	err := instance.store.Close()
	instance.store = nil
	if err != nil {
		return fmt.Errorf("关闭消息数据库: %w", err)
	}
	return nil
}

// OnObserve 保存本次观察到的消息，不参与消费者链
func (instance *statisticsPlugin) OnObserve(ctx context.Context, event *eventtype.Event) {
	if err := ctx.Err(); err != nil || instance.store == nil {
		return
	}
	record, ok := recordFromEvent(event)
	if !ok {
		return
	}
	if err := instance.store.Append(ctx, record); err != nil {
		slog.ErrorContext(ctx, "保存消息记录失败", "event_id", record.EventID, "error", err)
	}
}

// resolveDataDirectory 解析插件专属数据目录
func resolveDataDirectory() (string, error) {
	if configured := os.Getenv("GOLEM_PLUGIN_DATA_DIR"); configured != "" {
		return filepath.Abs(configured)
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(filepath.Dir(executable), "data", pluginID))
}

// main 启动消息统计插件
func main() {
	if err := plugin.Serve(&statisticsPlugin{}); err != nil {
		slog.Error("消息统计插件启动失败", "error", err)
		os.Exit(1)
	}
}
