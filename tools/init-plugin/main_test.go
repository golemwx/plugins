package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInitRejectsInvalidTarget 验证非法 ID 和现有目录均不会触发克隆或覆盖
func TestInitRejectsInvalidTarget(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, id := range []string{"", "../outside", "a b", "all", "CON", "v01", strings.Repeat("a", 65)} {
		if err := initPlugin(id, ""); err == nil || !strings.Contains(err.Error(), "插件 ID") {
			t.Errorf("非法 ID %q 未被拒绝：%v", id, err)
		}
	}
	if err := os.WriteFile("golem-plugin-weather", []byte("原有数据"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := initPlugin("weather", ""); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("应在拉取模板前拒绝已存在路径：%v", err)
	}
	if content, err := os.ReadFile("golem-plugin-weather"); err != nil || string(content) != "原有数据" {
		t.Fatalf("不应修改已有文件：%v", err)
	}
}

// TestCreateModule 验证渲染、工作区登记和无工作区时的独立初始化
func TestCreateModule(t *testing.T) {
	for _, mode := range []string{"workspace", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("GOWORK", "off")
			if mode == "workspace" {
				if err := os.WriteFile("go.work", []byte("go 1.27.3\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOWORK", "auto")
			}
			for name, content := range map[string]string{
				"go.mod.tmpl":    "module example.org/{{.ID}}\n\ngo 1.27.3\n",
				"main.go.tmpl":   "package main\n\nfunc main() { println(\"{{.ID}}\") }\n",
				"README.md.tmpl": "# {{.ID}}\n\n插件 {{.ID}}\n",
			} {
				if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			dest := "golem-plugin-daily-news"
			if err := createModule(".", dest, "daily-news"); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"go.mod", "main.go", "README.md"} {
				content, err := os.ReadFile(filepath.Join(dest, name))
				if err != nil || !strings.Contains(string(content), "daily-news") || strings.Contains(string(content), "{{.ID}}") {
					t.Fatalf("%s 未正确生成：%q, %v", name, content, err)
				}
			}
			if mode == "workspace" {
				work, err := os.ReadFile("go.work")
				if err != nil || !strings.Contains(string(work), "./"+dest) {
					t.Fatalf("新模块未加入工作区：%q, %v", work, err)
				}
			}
		})
	}
}

// TestIncompleteTemplate 验证缺少入口模板时不留下半成品
func TestIncompleteTemplate(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("go.mod.tmpl", []byte("module example.org/{{.ID}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := "golem-plugin-incomplete"
	if err := createModule(".", dest, "incomplete"); err == nil {
		t.Fatal("应拒绝缺少 main.go.tmpl 的模板")
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("失败后目标应不存在：%v", err)
	}
}
