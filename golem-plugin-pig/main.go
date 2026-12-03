package main

import (
	"log/slog"
	"os"

	"github.com/golemwx/plugins/pig/bot"
)

// main 启动 PiG 插件进程
func main() {
	if err := bot.Serve(); err != nil {
		slog.Error("Pig 插件启动失败", "error", err)
		os.Exit(1)
	}
}
