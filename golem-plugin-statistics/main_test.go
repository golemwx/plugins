package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	plugintype "github.com/golemwx/sdk/types/plugin"
)

// TestSubscriptionsObserveAllMessages 验证插件只以观察者订阅所有消息主题
func TestSubscriptionsObserveAllMessages(test *testing.T) {
	instance := &statisticsPlugin{}
	subscriptions := instance.Subscriptions()
	if len(subscriptions) != 1 || subscriptions[0].GetTopic() != topic.MessageAll ||
		subscriptions[0].GetMode() != plugintype.SubscribeModeObserver {
		test.Fatalf("Subscriptions() = %+v", subscriptions)
	}
	if _, ok := any(instance).(plugin.Consumer); ok {
		test.Fatal("统计插件不应参与消费者链")
	}
}

// TestOnLoadUsesPluginDataDirectory 验证插件按宿主指定目录打开独立数据库
func TestOnLoadUsesPluginDataDirectory(test *testing.T) {
	dataDir := filepath.Join(test.TempDir(), "plugin-data")
	test.Setenv("GOLEM_PLUGIN_DATA_DIR", dataDir)
	instance := &statisticsPlugin{}
	if err := instance.OnLoad(context.Background()); err != nil {
		test.Fatalf("OnLoad() error = %v", err)
	}
	if instance.store == nil {
		test.Fatal("OnLoad() 未打开消息数据库")
	}
	if _, err := os.Stat(filepath.Join(dataDir, databaseFileName)); err != nil {
		test.Fatalf("消息数据库文件不存在: %v", err)
	}
	if err := instance.OnUnload(context.Background()); err != nil {
		test.Fatalf("OnUnload() error = %v", err)
	}
	if instance.store != nil {
		test.Fatal("OnUnload() 后数据库句柄仍保留")
	}
}

// TestRecordFromEventIgnoresEventsWithoutMessage 验证观察到非消息载荷时不产生记录
func TestRecordFromEventIgnoresEventsWithoutMessage(test *testing.T) {
	record, ok := recordFromEvent(nil)
	if ok || record.Message != nil {
		test.Fatalf("recordFromEvent(nil) = (%+v, %t)", record, ok)
	}
}
