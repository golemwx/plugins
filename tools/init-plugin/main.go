package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// main 读取 Task 传入的参数并报告初始化结果
func main() {
	id := os.Getenv("PLUGIN_ID")
	if err := initPlugin(id, os.Getenv("PLUGIN_TEMPLATE_REPO")); err != nil {
		fmt.Fprintln(os.Stderr, "初始化失败：", err)
		os.Exit(1)
	}
	fmt.Printf("已创建 golem-plugin-%s，可运行 task build:%s\n", id, id)
}

// initPlugin 检查插件 ID 和目录，从模板仓库的默认分支生成模块
func initPlugin(id, repo string) error {
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`).MatchString(id) {
		return errors.New("插件 ID 只能包含 1 至 64 个英文字母、数字、连字符或下划线")
	}
	if regexp.MustCompile(`^(?i:all|con|prn|aux|nul|com[1-9]|lpt[1-9])$|^v(1|0[0-9]*)$`).MatchString(id) {
		return fmt.Errorf("%q 是保留名称，不能用作插件 ID", id)
	}
	dest := "golem-plugin-" + id
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%s 已存在，不会覆盖", dest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	cloneDir, err := os.MkdirTemp("", "golem-plugin-template-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(cloneDir) }()
	clone := exec.Command("git", "clone", "--depth=1", "--no-tags", "--", repo, cloneDir)
	clone.Stderr = os.Stderr
	if err := clone.Run(); err != nil {
		return fmt.Errorf("克隆模板仓库：%w", err)
	}
	return createModule(cloneDir, dest, id)
}

// createModule 只写入模板约定的文件，失败时撤销本次创建的目录
func createModule(source, dest, id string) (err error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dest))
		}
	}()

	for _, name := range []string{"go.mod", "main.go", "README.md"} {
		content, err := root.ReadFile(name + ".tmpl")
		if err != nil {
			return fmt.Errorf("读取模板：%w", err)
		}
		if !strings.Contains(string(content), "{{.ID}}") {
			return fmt.Errorf("%s.tmpl 缺少 {{.ID}} 标记", name)
		}
		rendered := strings.ReplaceAll(string(content), "{{.ID}}", id)
		if err := os.WriteFile(filepath.Join(dest, name), []byte(rendered), 0o644); err != nil {
			return err
		}
	}

	work, err := exec.Command("go", "env", "GOWORK").Output()
	if err != nil {
		return fmt.Errorf("检测 Go 工作区：%w", err)
	}
	cmd := exec.Command("go", "-C", dest, "mod", "tidy")
	if workspace := strings.TrimSpace(string(work)); workspace != "" && workspace != "off" {
		cmd = exec.Command("go", "work", "use", "./"+dest)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s：%w", cmd, err)
	}
	return nil
}
