package bot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestEnsureDefaultPiGFilesCreatesTemplates 验证默认 PiG 配置模板可用且不会覆盖已有文件。
func TestEnsureDefaultPiGFilesCreatesTemplates(t *testing.T) {
	dataDir := t.TempDir()
	agentDir := filepath.Join(dataDir, "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureDefaultPiGFiles(dataDir); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(agentDir, "settings.json")
	settingsContent, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		DefaultProvider string `json:"defaultProvider"`
		DefaultModel    string `json:"defaultModel"`
	}
	if err := json.Unmarshal(settingsContent, &settings); err != nil {
		t.Fatalf("默认 settings.json 不是有效 JSON: %v", err)
	}
	if settings.DefaultProvider != "openai-compatible" || settings.DefaultModel != "gpt-4o-mini" {
		t.Fatalf("默认 settings.json 未选择模板模型: %+v", settings)
	}
	existingSettings := []byte(`{"defaultProvider":"custom","defaultModel":"custom-model"}`)
	if err := os.WriteFile(settingsPath, existingSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDefaultPiGFiles(dataDir); err != nil {
		t.Fatal(err)
	}

	modelsContent, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var models struct {
		Providers map[string]struct {
			APIKey string `json:"apiKey"`
			Models []struct {
				ID   string             `json:"id"`
				Cost map[string]float64 `json:"cost"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(modelsContent, &models); err != nil {
		t.Fatalf("默认 models.json 不是有效 JSON: %v", err)
	}
	provider, exists := models.Providers["openai-compatible"]
	if !exists || provider.APIKey != "$PIG_MODEL_API_KEY" || len(provider.Models) != 1 || provider.Models[0].ID != "gpt-4o-mini" {
		t.Fatalf("默认模型配置不正确: %+v", models)
	}
	if provider.Models[0].Cost["input"] != 0 || provider.Models[0].Cost["output"] != 0 {
		t.Fatalf("模板成本应为零值: %+v", provider.Models[0].Cost)
	}
	gotSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSettings) != string(existingSettings) {
		t.Fatalf("ensureDefaultPiGFiles 覆盖了已有 settings.json: %s", gotSettings)
	}
	if _, err := os.Stat(filepath.Join(dataDir, ".env.example")); err != nil {
		t.Fatalf("缺少 .env.example: %v", err)
	}
}

// TestLoadDotEnvLoadsValuesWithoutOverridingProcessEnvironment 验证 .env 值解析和环境变量优先级。
func TestLoadDotEnvLoadsValuesWithoutOverridingProcessEnvironment(t *testing.T) {
	const processKey = "PIG_DOTENV_TEST_PROCESS_KEY"
	const fileKey = "PIG_DOTENV_TEST_FILE_KEY"
	const quotedKey = "PIG_DOTENV_TEST_QUOTED_KEY"
	const commentKey = "PIG_DOTENV_TEST_COMMENT_KEY"
	t.Setenv(processKey, "process-value")
	for _, name := range []string{fileKey, quotedKey, commentKey} {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Unsetenv(name) })
	}
	path := filepath.Join(t.TempDir(), ".env")
	content := "# ignored\n" + processKey + "=file-value\nexport " + fileKey + "=from-file\n" + quotedKey + `="quoted value"` + "\n" + commentKey + "=value # comment\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		processKey: "process-value",
		fileKey:    "from-file",
		quotedKey:  "quoted value",
		commentKey: "value",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("os.Getenv(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestLoadDotEnvRejectsMalformedInput 验证错误配置不会部分写入进程环境。
func TestLoadDotEnvRejectsMalformedInput(t *testing.T) {
	const key = "PIG_DOTENV_TEST_MALFORMED_KEY"
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(key) })
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(key+"=value\nINVALID LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(path); err == nil {
		t.Fatal("loadDotEnv() 对无效文件应返回错误")
	}
	if value, exists := os.LookupEnv(key); exists {
		t.Fatalf("解析失败不应写入环境变量，得到 %q", value)
	}
}
