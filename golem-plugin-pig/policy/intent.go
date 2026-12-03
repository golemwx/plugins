package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
)

const (
	// systemOneRequestTimeout 限制单次 SystemOne 请求时间
	systemOneRequestTimeout = 4 * time.Second
	// systemOneMaxBodyBytes 限制 SystemOne 响应体大小
	systemOneMaxBodyBytes = 64 * 1024
	// systemOneMaxTextBytes 限制发送给 SystemOne 的消息长度
	systemOneMaxTextBytes = 32 * 1024
)

type IntentClassifier interface {
	// Configured 报告意图识别所需配置是否齐全
	Configured() bool
	// ShouldReply 判断当前群消息是否值得回复
	ShouldReply(context.Context, string) (bool, error)
}

type SystemOneClassifier struct {
	settings SystemOneConfig // 请求和判定阈值
	client   *http.Client    // 限时且不跟随重定向的 HTTP 客户端
	endpoint string          // 由受限 Workspace 和区域构造的 API 地址
}

// newSystemOneClassifier 构造带请求超时和重定向限制的客户端
func NewSystemOneClassifier(settings SystemOneConfig) *SystemOneClassifier {
	return &SystemOneClassifier{
		settings: settings,
		client: &http.Client{
			Timeout: systemOneRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		endpoint: systemOneEndpoint(settings),
	}
}

// systemOneEndpoint 仅使用通过字符白名单校验的 API 主机标识
func systemOneEndpoint(settings SystemOneConfig) string {
	if !validSystemOnePart(settings.WorkspaceID, true) || !validSystemOnePart(settings.Region, false) {
		return ""
	}
	endpoint := "https://" + settings.WorkspaceID + "." + settings.Region + ".maas.aliyuncs.com/compatible-mode/v1/systemone"
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	return endpoint
}

// Configured 检查 SystemOne API 地址和密钥环境变量
func (classifier *SystemOneClassifier) Configured() bool {
	if classifier == nil || classifier.endpoint == "" {
		return false
	}
	return strings.TrimSpace(os.Getenv(classifier.settings.APIKeyEnv)) != ""
}

// ShouldReply 请求 SystemOne 并按概率阈值判断是否回复
func (classifier *SystemOneClassifier) ShouldReply(ctx context.Context, content string) (bool, error) {
	if !classifier.Configured() {
		return false, errors.New("SystemOne 未配置 workspace 或 API Key")
	}
	if strings.TrimSpace(content) == "" || len(content) > systemOneMaxTextBytes {
		return false, errors.New("消息文本为空或超出 SystemOne 请求上限")
	}
	requestPayload := struct {
		Model     string         `json:"model"`
		State     map[string]any `json:"state"`
		Questions map[string]any `json:"questions"`
	}{
		Model: "decision-model",
		State: map[string]any{"conversation_type": "group", "message": content},
		Questions: map[string]any{
			"should_reply": map[string]any{
				"type":         "noul",
				"instructions": "当前消息是否需要机器人在群聊中回复？",
				"criteria":     map[string]string{"true": "需要回复", "false": "不需要回复"},
			},
		},
	}
	body, err := json.Marshal(requestPayload)
	if err != nil {
		return false, fmt.Errorf("编码 SystemOne 请求: %w", err)
	}
	requestContext, cancel := context.WithTimeout(ctx, systemOneRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, classifier.endpoint, bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("创建 SystemOne 请求: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(os.Getenv(classifier.settings.APIKeyEnv)))
	request.Header.Set("Content-Type", "application/json")
	response, err := classifier.client.Do(request)
	if err != nil {
		return false, fmt.Errorf("请求 SystemOne: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return false, fmt.Errorf("SystemOne 返回 HTTP %d", response.StatusCode)
	}
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, systemOneMaxBodyBytes+1))
	if err != nil {
		return false, fmt.Errorf("读取 SystemOne 响应: %w", err)
	}
	if len(responseBody) > systemOneMaxBodyBytes {
		return false, errors.New("SystemOne 响应超过大小上限")
	}
	var decoded struct {
		Answers map[string]struct {
			Noul *float64 `json:"noul"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(responseBody, &decoded); err != nil {
		return false, fmt.Errorf("解析 SystemOne 响应: %w", err)
	}
	answer, exists := decoded.Answers["should_reply"]
	if !exists || answer.Noul == nil || *answer.Noul < 0 || *answer.Noul > 1 {
		return false, errors.New("SystemOne 响应缺少有效的 should_reply.noul")
	}
	return *answer.Noul >= classifier.settings.YesThreshold, nil
}

// containsMention 按 Unicode 字符边界匹配机器人名称
func ContainsMention(content, name string) bool {
	normalizedContent := normalizeMentionText(content)
	normalizedName := normalizeMentionText(strings.TrimSpace(name))
	if normalizedContent == "" || normalizedName == "" {
		return false
	}
	searchFrom := 0
	for searchFrom < len(normalizedContent) {
		relativeIndex := strings.Index(normalizedContent[searchFrom:], normalizedName)
		if relativeIndex < 0 {
			return false
		}
		start := searchFrom + relativeIndex
		end := start + len(normalizedName)
		beforeOK := start == 0 || mentionBoundaryBefore(normalizedContent[:start])
		afterOK := end == len(normalizedContent) || mentionBoundaryAfter(normalizedContent[end:])
		if beforeOK && afterOK {
			return true
		}
		searchFrom = start + len(normalizedName)
	}
	return false
}

// normalizeMentionText 统一大小写和全角 ASCII 字符
func normalizeMentionText(value string) string {
	return strings.ToLower(strings.Map(func(character rune) rune {
		if character == '\u3000' {
			return ' '
		}
		if character >= '\uff01' && character <= '\uff5e' {
			return character - 0xfee0
		}
		return character
	}, value))
}

// mentionBoundaryBefore 判断点名前缀是否为词边界
func mentionBoundaryBefore(value string) bool {
	last, _ := lastRune(value)
	return !mentionWordRune(last) || last == '@'
}

// mentionBoundaryAfter 判断点名后缀是否为词边界
func mentionBoundaryAfter(value string) bool {
	first, _ := firstRune(value)
	return !mentionWordRune(first)
}

// mentionWordRune 判断字符是否属于字母、数字或组合标记
func mentionWordRune(value rune) bool {
	return unicode.IsLetter(value) || unicode.IsNumber(value) || unicode.IsMark(value)
}

// firstRune 返回字符串首字符
func firstRune(value string) (rune, bool) {
	for _, character := range value {
		return character, true
	}
	return 0, false
}

// lastRune 返回字符串末字符
func lastRune(value string) (rune, bool) {
	var last rune
	for _, character := range value {
		last = character
	}
	return last, last != 0
}
