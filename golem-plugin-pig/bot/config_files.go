package bot

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxDotEnvBytes = 64 * 1024

const defaultModelsJSON = `{
  "providers": {
    "openai-compatible": {
      "baseUrl": "https://api.openai.com/v1",
      "api": "openai-completions",
      "apiKey": "$PIG_MODEL_API_KEY",
      "models": [
        {
          "id": "gpt-4o-mini",
          "name": "gpt-4o-mini",
          "reasoning": false,
          "input": ["text", "image"],
          "cost": {
            "input": 0,
            "output": 0,
            "cacheRead": 0,
            "cacheWrite": 0
          },
          "contextWindow": 128000,
          "maxTokens": 16384
        }
      ]
    }
  }
}
`

const defaultPiGSettingsJSON = `{
  "defaultProvider": "openai-compatible",
  "defaultModel": "gpt-4o-mini"
}
`

const defaultDotEnvExample = `# 主模型 API Key；默认 models.json 使用此变量名
PIG_MODEL_API_KEY=replace-with-your-provider-api-key

# 可选：配置 SystemOne 意图识别时使用
SYSTEMONE_API_KEY=replace-with-your-systemone-api-key
`

// ensureDefaultPiGFiles 仅在配置文件缺失时创建默认模板。
func ensureDefaultPiGFiles(dataDir string) error {
	files := []struct {
		path    string
		content string
	}{
		{path: filepath.Join(dataDir, "agent", "models.json"), content: defaultModelsJSON},
		{path: filepath.Join(dataDir, "agent", "settings.json"), content: defaultPiGSettingsJSON},
		{path: filepath.Join(dataDir, ".env.example"), content: defaultDotEnvExample},
	}
	for _, file := range files {
		if err := createFileIfMissing(file.path, file.content); err != nil {
			return fmt.Errorf("创建默认配置模板 %s: %w", file.path, err)
		}
	}
	return nil
}

// createFileIfMissing 独占创建文件且不覆盖管理员已有配置。
func createFileIfMissing(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := file.WriteString(content); err != nil {
		return errors.Join(err, file.Close())
	}
	return file.Close()
}

// loadDotEnv 将数据目录下的简单 KEY=VALUE 文件加载为进程环境变量。
func loadDotEnv(path string) error {
	fileInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fileInfo.Mode().IsRegular() || fileInfo.Size() > maxDotEnvBytes {
		return errors.New(".env 必须是小于等于 64 KiB 的普通文件")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maxDotEnvBytes+1))
	if err != nil {
		return err
	}
	if len(content) > maxDotEnvBytes {
		return errors.New(".env 文件超过 64 KiB")
	}

	values := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		name, rawValue, found := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !found || !validDotEnvName(name) {
			return fmt.Errorf(".env 第 %d 行格式无效", lineNumber)
		}
		value, err := parseDotEnvValue(rawValue)
		if err != nil {
			return fmt.Errorf(".env 第 %d 行格式无效: %w", lineNumber, err)
		}
		values[name] = value
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	for name, value := range values {
		if _, exists := os.LookupEnv(name); exists {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("设置 .env 环境变量 %s: %w", name, err)
		}
	}
	return nil
}

// parseDotEnvValue 解析不执行 shell 展开或命令替换的环境变量值。
func parseDotEnvValue(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if value[0] == '\'' || value[0] == '"' {
		quote := value[0]
		if len(value) < 2 || value[len(value)-1] != quote {
			return "", errors.New("引号不匹配")
		}
		value = value[1 : len(value)-1]
		if quote == '"' {
			unquoted, err := strconv.Unquote("\"" + value + "\"")
			if err != nil {
				return "", err
			}
			return unquoted, nil
		}
		return value, nil
	}
	if commentIndex := strings.Index(value, " #"); commentIndex >= 0 {
		value = strings.TrimSpace(value[:commentIndex])
	}
	return value, nil
}

// validDotEnvName 检查常见环境变量名称格式。
func validDotEnvName(name string) bool {
	if name == "" {
		return false
	}
	for index, character := range name {
		if character == '_' || (character >= 'A' && character <= 'Z') || (character >= 'a' && character <= 'z') || (index > 0 && character >= '0' && character <= '9') {
			continue
		}
		return false
	}
	return true
}
