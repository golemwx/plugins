package policy

import "testing"

// TestSettingsValidate 验证策略配置的自定义校验和默认补全
func TestSettingsValidate(t *testing.T) {
	tests := []struct {
		name     string
		settings Config
		wantErr  bool
	}{
		{
			name: "valid defaults",
			settings: Config{
				DefaultGroup: GroupPolicy{Probability: 10, Persona: "default"},
				Groups:       map[string]GroupPolicy{},
				SystemOne:    SystemOneConfig{WorkspaceID: "workspace_1", Region: "cn-beijing", APIKeyEnv: "SYSTEMONE_API_KEY", YesThreshold: 0.5},
			},
		},
		{
			name: "invalid group probability",
			settings: Config{
				DefaultGroup: GroupPolicy{Persona: "default"},
				Groups:       map[string]GroupPolicy{"room": {Probability: 101}},
			},
			wantErr: true,
		},
		{
			name: "invalid persona path",
			settings: Config{
				DefaultGroup: GroupPolicy{Persona: "../outside"},
				Groups:       map[string]GroupPolicy{},
			},
			wantErr: true,
		},
		{
			name: "invalid systemone environment name",
			settings: Config{
				DefaultGroup: GroupPolicy{Persona: "default"},
				Groups:       map[string]GroupPolicy{},
				SystemOne:    SystemOneConfig{WorkspaceID: "workspace", Region: "cn-beijing", APIKeyEnv: "bad-name", YesThreshold: 0.5},
			},
			wantErr: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.settings.Validate()
			if (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

// TestSettingsGroupPolicy 验证单群覆盖继承默认人格
func TestSettingsGroupPolicy(t *testing.T) {
	value := Config{
		DefaultGroup: GroupPolicy{Probability: 20, IntentEnabled: true, Persona: "default"},
		Groups: map[string]GroupPolicy{
			"room": {Probability: 5, IntentEnabled: false},
		},
	}
	if got := value.ForGroup("room"); got.Persona != "default" || got.Probability != 5 || got.IntentEnabled {
		t.Fatalf("ForGroup(room) = %+v, want group override with default persona", got)
	}
	if got := value.ForGroup("other"); got.Persona != "default" || got.Probability != 20 || !got.IntentEnabled {
		t.Fatalf("ForGroup(other) = %+v, want default policy", got)
	}
}

// TestEmojiCollectionScopeDefaultsAndValidates 验证旧配置默认只收管理员私聊
func TestEmojiCollectionScopeDefaultsAndValidates(t *testing.T) {
	if got := Default().CollectionScope(); got != "owner_private" {
		t.Fatalf("Default().CollectionScope() = %q, want owner_private", got)
	}
	legacy := Config{}
	if got := legacy.CollectionScope(); got != "owner_private" {
		t.Fatalf("legacy CollectionScope() = %q, want owner_private", got)
	}
	for _, scope := range []string{"owner_private", "private", "all", "off"} {
		value := Config{EmojiCollection: scope}
		if err := value.Validate(); err != nil {
			t.Errorf("Validate(%q): %v", scope, err)
		}
	}
}

// TestCloneSettingsIsolatesSlices 验证配置副本不会共享可变集合
func TestCloneSettingsIsolatesSlices(t *testing.T) {
	original := Config{
		MentionNames: []string{"pig"},
		Groups:       map[string]GroupPolicy{"room": {Probability: 10}},
	}
	cloned := Clone(original)
	cloned.MentionNames[0] = "agent"
	cloned.Groups["room"] = GroupPolicy{Probability: 90}
	if original.MentionNames[0] != "pig" || original.Groups["room"].Probability != 10 {
		t.Fatal("Clone() 共享了原配置的集合字段")
	}
}
