package bot

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEnsureDefaultPersonaCreatesAndPreservesCustomization 验证默认人格创建和自定义内容保护。
func TestEnsureDefaultPersonaCreatesAndPreservesCustomization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.md")
	if err := ensureDefaultPersona(path); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != defaultPersonaPrompt {
		t.Fatal("新建人格文件内容与默认人格不一致")
	}

	customPersona := []byte("我自己写的人格，不应被升级覆盖。\n")
	if err := os.WriteFile(path, customPersona, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDefaultPersona(path); err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(customPersona) {
		t.Fatal("ensureDefaultPersona 覆盖了管理员自定义人格")
	}
}

// TestEnsureDefaultPersonaUpgradesLegacyDefaults 验证旧版默认人格会升级而自定义人格不受影响。
func TestEnsureDefaultPersonaUpgradesLegacyDefaults(t *testing.T) {
	tests := map[string]string{
		"previous default": previousDefaultPersonaPrompt,
		"initial default":  initialDefaultPersonaPrompt + "\n",
	}
	for name, legacyContent := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "default.md")
			if err := os.WriteFile(path, []byte(legacyContent), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := ensureDefaultPersona(path); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != defaultPersonaPrompt {
				t.Fatal("旧版默认人格未升级")
			}
		})
	}
}
