package policy

import (
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

const defaultMaxMediaBytes = 10 * 1024 * 1024

// Config 保存插件回复策略和 SystemOne 配置。
type Config struct {
	PrivateEnabled  bool                   `toml:"private_enabled"`                                                           // 是否处理私聊入站消息
	EmojiCollection string                 `toml:"emoji_collection" validate:"omitempty,oneof=owner_private private all off"` // 允许收藏表情的消息来源
	DefaultGroup    GroupPolicy            `toml:"default_group"`                                                             // 全局默认群聊策略
	Groups          map[string]GroupPolicy `toml:"groups"`                                                                    // 单群策略覆盖
	MentionNames    []string               `toml:"mention_names"`                                                             // 机器人文本点名名称
	SystemOne       SystemOneConfig        `toml:"systemone"`                                                                 // SystemOne 意图识别配置
	WorkerCount     int                    `toml:"worker_count" validate:"gte=1,lte=32"`                                      // 异步处理 Worker 数量
	QueueCapacity   int                    `toml:"queue_capacity" validate:"gte=1,lte=8192"`                                  // 最大排队任务数
	AgentTimeout    int                    `toml:"agent_timeout_seconds" validate:"gte=5,lte=300"`                            // Agent 单轮超时秒数
	MaxMediaBytes   int64                  `toml:"max_media_bytes" validate:"gte=1024,lte=52428800"`                          // 媒体下载最大字节数
}

// GroupPolicy 保存群聊概率、意图识别和人格覆盖。
type GroupPolicy struct {
	Probability   int    `toml:"probability" validate:"gte=0,lte=100"` // 未点名群消息回复概率
	IntentEnabled bool   `toml:"intent_enabled"`                       // 是否启用 SystemOne 判断
	Persona       string `toml:"persona"`                              // 当前群人格 ID
}

// SystemOneConfig 保存 SystemOne 请求所需的非密钥参数。
type SystemOneConfig struct {
	WorkspaceID  string  `toml:"workspace_id"`                         // 百炼 Workspace 标识
	Region       string  `toml:"region"`                               // 百炼服务区域
	APIKeyEnv    string  `toml:"api_key_env"`                          // 保存 API Key 的环境变量名
	YesThreshold float64 `toml:"yes_threshold" validate:"gte=0,lte=1"` // 判定为需要回复的最小概率
}

// Default 返回群聊概率默认为零的安全配置。
func Default() Config {
	return Config{
		PrivateEnabled:  true,
		EmojiCollection: "owner_private",
		DefaultGroup: GroupPolicy{
			Probability:   0,
			IntentEnabled: true,
			Persona:       "default",
		},
		Groups:        map[string]GroupPolicy{},
		MentionNames:  []string{},
		SystemOne:     SystemOneConfig{Region: "cn-beijing", APIKeyEnv: "SYSTEMONE_API_KEY", YesThreshold: 0.5},
		WorkerCount:   4,
		QueueCapacity: 256,
		AgentTimeout:  60,
		MaxMediaBytes: defaultMaxMediaBytes,
	}
}

// Validate 检查可变策略和环境变量名称
func (value *Config) Validate() error {
	if value == nil {
		return errors.New("Pig 配置不能为空")
	}
	if value.Groups == nil {
		value.Groups = map[string]GroupPolicy{}
	}
	if value.MentionNames == nil {
		value.MentionNames = []string{}
	}
	for groupID := range value.Groups {
		if strings.TrimSpace(groupID) == "" {
			return errors.New("群聊策略的群标识不能为空")
		}
		if policy := value.Groups[groupID]; policy.Probability < 0 || policy.Probability > 100 {
			return errors.New("群聊回复概率必须在 0 到 100 之间")
		} else if policy.Persona != "" && !ValidPersonaID(policy.Persona) {
			return errors.New("群聊人格 ID 只能包含字母、数字、短横线和下划线")
		}
	}
	if value.DefaultGroup.Probability < 0 || value.DefaultGroup.Probability > 100 {
		return errors.New("默认群聊回复概率必须在 0 到 100 之间")
	}
	if value.DefaultGroup.Persona == "" {
		value.DefaultGroup.Persona = "default"
	}
	if !ValidPersonaID(value.DefaultGroup.Persona) {
		return errors.New("默认人格 ID 只能包含字母、数字、短横线和下划线")
	}
	if math.IsNaN(value.SystemOne.YesThreshold) || math.IsInf(value.SystemOne.YesThreshold, 0) || value.SystemOne.YesThreshold < 0 || value.SystemOne.YesThreshold > 1 {
		return errors.New("SystemOne 判定阈值必须在 0 到 1 之间")
	}
	if value.SystemOne.WorkspaceID != "" && !validSystemOnePart(value.SystemOne.WorkspaceID, true) {
		return errors.New("SystemOne Workspace ID 格式无效")
	}
	if value.SystemOne.Region != "" && !validSystemOnePart(value.SystemOne.Region, false) {
		return errors.New("SystemOne 区域格式无效")
	}
	if value.SystemOne.APIKeyEnv != "" {
		if !validEnvironmentName(value.SystemOne.APIKeyEnv) {
			return errors.New("SystemOne API Key 环境变量名称无效")
		}
	}
	for _, name := range value.MentionNames {
		if !utf8.ValidString(name) || strings.TrimSpace(name) == "" || len(name) > 128 {
			return errors.New("机器人点名名称不能为空且长度不能超过 128 字节")
		}
	}
	value.WorkerCount = clamp(value.WorkerCount, 1, 32)
	value.QueueCapacity = clamp(value.QueueCapacity, 1, 8192)
	return nil
}

// ValidPersonaID 检查人格标识并拒绝路径分隔符和隐藏目录形式。
func ValidPersonaID(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if character != '-' && character != '_' && (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

// validSystemOnePart 校验将写入 API 域名的 workspace 和 region 标识。
func validSystemOnePart(value string, allowUnderscore bool) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character == '-' || (allowUnderscore && character == '_') || (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') {
			continue
		}
		return false
	}
	return true
}

// validEnvironmentName 只接受常见的大写环境变量名称字符。
func validEnvironmentName(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, character := range value {
		if character == '_' || (character >= 'A' && character <= 'Z') || (index > 0 && character >= '0' && character <= '9') {
			continue
		}
		return false
	}
	return true
}

// groupPolicy 返回指定群覆盖或全局群聊策略
func (value Config) ForGroup(groupID string) GroupPolicy {
	if override, exists := value.Groups[groupID]; exists {
		if override.Persona == "" {
			override.Persona = value.DefaultGroup.Persona
		}
		return override
	}
	return value.DefaultGroup
}

// personaFor 解析当前会话生效的人格 ID
func (value Config) PersonaFor(conversation string, isGroup bool) string {
	persona := value.DefaultGroup.Persona
	if !isGroup {
		persona = "default"
	} else {
		persona = value.ForGroup(conversation).Persona
	}
	if persona == "" {
		return "default"
	}
	return persona
}

// CollectionScope 为尚未声明表情策略的旧配置提供保守默认值
func (value Config) CollectionScope() string {
	if value.EmojiCollection == "" {
		return "owner_private"
	}
	return value.EmojiCollection
}

// Clone 复制集合字段以避免配置快照在并发调用间共享
func Clone(value Config) Config {
	cloned := value
	cloned.MentionNames = slices.Clone(value.MentionNames)
	cloned.Groups = make(map[string]GroupPolicy, len(value.Groups))
	for groupID, policy := range value.Groups {
		cloned.Groups[groupID] = policy
	}
	return cloned
}

func clamp(value, minimum, maximum int) int {
	return min(max(value, minimum), maximum)
}
