package bot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golemwx/plugins/pig/memory"
)

// TestAppendMemoryToolWritesOnlyCurrentConversation 验证模型工具确实落盘且不串会话
func TestAppendMemoryToolWritesOnlyCurrentConversation(t *testing.T) {
	root := t.TempDir()
	instance := &pigPlugin{memories: memory.New(root)}
	for _, test := range []struct {
		conversation, directory string
		group                   bool
	}{{"alice", "private", false}, {"room@chatroom", "groups", true}} {
		t.Run(test.directory, func(t *testing.T) {
			for _, tool := range instance.agentTools(&mediaScope{}, test.conversation, test.group) {
				if tool.Name() != "append_memory" {
					continue
				}
				result, err := tool.Execute(t.Context(), "id", json.RawMessage(`{"content":"喝茶不加糖"}`), nil)
				if err != nil || result.IsError {
					t.Fatalf("写入失败：%v, %v", result, err)
				}
			}
			content, err := os.ReadFile(filepath.Join(root, "memory", test.directory, conversationHash(test.conversation)+".md"))
			if err != nil || !strings.Contains(string(content), "喝茶不加糖") {
				t.Fatalf("记忆未落盘：%v", err)
			}
			other, err := instance.readMemory("other", test.group)
			if err != nil || strings.Contains(other, "喝茶不加糖") {
				t.Fatalf("不应从其他会话读到这条记忆：%v, %v", other, err)
			}
		})
	}
}
