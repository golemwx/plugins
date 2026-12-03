package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
)

const (
	maxMusicResponseBytes = 1 << 20
)

type musicPlugin struct {
	Messages   message.Ability // 音乐卡片发送能力
	httpClient *http.Client    // 可替换的 HTTP 客户端
	apiKey     string          // 点歌 API 密钥
	apiURL     string          // 可替换的点歌 API 地址
}

type musicResult struct {
	ID       string // 歌曲 ID
	Song     string // 歌曲名称
	Singer   string // 歌手名称
	ShareURL string // 歌曲分享地址
	AudioURL string // 音频文件地址
	Cover    string // 专辑封面地址
	Lyric    string // 歌词
	Duration int32  // 歌曲时长，单位为秒
}

type cyAPIMusicResponse struct {
	ID      string `json:"id"`   // 歌曲 ID
	Name    string `json:"name"` // 歌曲名称
	Artists []struct {
		Name string `json:"name"` // 歌手名称
	} `json:"artists"`
	Link  string `json:"link"` // 歌曲分享地址
	URL   string `json:"url"`  // 音频文件地址
	Cover struct {
		Small  string `json:"small"`  // 小尺寸封面
		Medium string `json:"medium"` // 中尺寸封面
		Large  string `json:"large"`  // 大尺寸封面
	} `json:"cover"`
	Lyric struct {
		Text string `json:"text"` // 歌词文本
	} `json:"lyric"`
	Duration int32 `json:"duration"` // 歌曲时长，单位为秒
}

// Metadata 声明音乐点播插件的元数据
func (*musicPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          "music",
		Name:        "音乐点播",
		Description: "通过关键词搜索歌曲并发送音乐卡片",
		Author:      "Golem",
		Version:     "1.0.0",
		Priority:    10,
		Next:        false,
	}
}

// Subscriptions 声明入站文本消息消费者
func (*musicPlugin) Subscriptions() []*plugintype.Subscription {
	return []*plugintype.Subscription{{Topic: topic.MessageText, Mode: plugintype.SubscribeModeConsumer}}
}

// OnConsume 处理音乐点播命令并发送搜索结果
func (instance *musicPlugin) OnConsume(ctx context.Context, event *eventtype.Event) bool {
	incoming := event.GetMessage()
	songName, matched := parseMusicCommand(incoming.GetContent())
	if !matched {
		return false
	}

	sender := incoming.GetSender()
	if sender == nil || sender.GetUsername() == "" {
		slog.WarnContext(ctx, "音乐点播消息缺少会话联系人")
		return true
	}
	if songName == "" {
		if err := instance.replyText(ctx, sender.GetUsername(), "请提供歌曲名称，例如：点歌 夜曲"); err != nil {
			slog.ErrorContext(ctx, "发送点歌用法提示失败", "error", err)
		}
		return true
	}

	result, err := searchMusic(ctx, instance.httpClient, instance.apiURL, instance.apiKey, songName)
	if err != nil {
		slog.ErrorContext(ctx, "音乐搜索失败", "error", err)
		if replyErr := instance.replyText(ctx, sender.GetUsername(), "歌曲搜索失败，请稍后重试或换个关键词"); replyErr != nil {
			slog.ErrorContext(ctx, "发送音乐搜索失败提示失败", "error", replyErr)
		}
		return true
	}

	_, err = instance.Messages.Send(ctx, buildMusicMessage(sender.GetUsername(), result))
	if err != nil {
		slog.ErrorContext(ctx, "音乐卡片发送失败", "error", err)
		if replyErr := instance.replyText(ctx, sender.GetUsername(), "歌曲已找到，但音乐卡片发送失败，请稍后重试"); replyErr != nil {
			slog.ErrorContext(ctx, "发送音乐卡片失败提示失败", "error", replyErr)
		}
		return true
	}
	return true
}

// replyText 向点歌命令所在会话发送用户可见的文本反馈
func (instance *musicPlugin) replyText(ctx context.Context, receiver, content string) error {
	_, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type:     &message.TypeText,
		Receiver: &contacttype.Contact{Username: receiver},
		Content:  content,
		Data: &messagetype.Message_Text{Text: &messagetype.Text{
			Content: content,
		}},
	})
	return err
}

// parseMusicCommand 提取支持的点歌前缀和歌曲名称
func parseMusicCommand(content string) (string, bool) {
	content = strings.TrimSpace(content)
	if content == "音乐" || content == "点歌" || strings.EqualFold(content, "music") {
		return "", true
	}
	for _, prefix := range []string{"音乐 ", "点歌 "} {
		if after, ok := strings.CutPrefix(content, prefix); ok {
			return strings.TrimSpace(after), true
		}
	}

	if strings.HasPrefix(strings.ToLower(content), "music ") {
		return strings.TrimSpace(content[len("music "):]), true
	}
	return "", false
}

// searchMusic 请求接口并解析选中的歌曲详情
func searchMusic(ctx context.Context, client *http.Client, endpoint, apiKey, songName string) (*musicResult, error) {
	parsedURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("解析音乐搜索地址: %w", err)
	}
	query := parsedURL.Query()
	query.Set("apikey", apiKey)
	query.Set("msg", songName)
	query.Set("n", "1")
	query.Set("num", "20")
	query.Set("type", "json")
	parsedURL.RawQuery = query.Encode()

	requestContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("创建音乐搜索请求: %s", redactAPIKey(err.Error(), apiKey))
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求音乐搜索接口: %s", redactAPIKey(err.Error(), apiKey))
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("音乐搜索接口返回 HTTP 状态码 %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMusicResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取音乐搜索响应: %w", err)
	}
	if len(body) > maxMusicResponseBytes {
		return nil, fmt.Errorf("音乐搜索响应超过 %d 字节限制", maxMusicResponseBytes)
	}
	result, err := parseCyAPIMusicResponse(body)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// parseCyAPIMusicResponse 校验接口结果并转换音乐卡片字段
func parseCyAPIMusicResponse(body []byte) (*musicResult, error) {
	var response cyAPIMusicResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("解析音乐搜索响应: %w", err)
	}

	result := musicResult{
		ID:       strings.TrimSpace(response.ID),
		Song:     strings.TrimSpace(response.Name),
		ShareURL: strings.TrimSpace(response.Link),
		AudioURL: strings.TrimSpace(response.URL),
		Cover:    strings.TrimSpace(response.Cover.Large),
		Lyric:    strings.TrimSpace(response.Lyric.Text),
		Duration: response.Duration,
	}
	if result.Cover == "" {
		result.Cover = strings.TrimSpace(response.Cover.Medium)
	}
	if result.Cover == "" {
		result.Cover = strings.TrimSpace(response.Cover.Small)
	}
	if result.ID == "" || result.Song == "" || result.ShareURL == "" || result.AudioURL == "" {
		return nil, fmt.Errorf("音乐搜索结果缺少歌曲 ID、名称、分享地址或播放地址")
	}

	artists := make([]string, 0, len(response.Artists))
	for _, artist := range response.Artists {
		if name := strings.TrimSpace(artist.Name); name != "" {
			artists = append(artists, name)
		}
	}
	result.Singer = strings.Join(artists, "/")
	if result.Singer == "" {
		result.Singer = "未知歌手"
	}
	return &result, nil
}

// redactAPIKey 清理 HTTP 错误中可能包含的查询密钥
func redactAPIKey(message, apiKey string) string {
	if apiKey == "" {
		return message
	}
	message = strings.ReplaceAll(message, apiKey, "[redacted]")
	return strings.ReplaceAll(message, url.QueryEscape(apiKey), "[redacted]")
}

// buildMusicMessage 将搜索结果转换为新版 SDK 的音乐消息载荷
func buildMusicMessage(receiver string, result *musicResult) *messagetype.Message {
	return &messagetype.Message{
		Type:     &message.TypeMusic,
		Receiver: &contacttype.Contact{Username: receiver},
		Content:  fmt.Sprintf("[音乐] %s - %s", result.Song, result.Singer),
		Data: &messagetype.Message_Music{Music: &messagetype.Music{
			Title:       result.Song,
			Description: result.Singer,
			Artist:      result.Singer,
			URL:         result.ShareURL,
			AudioURL:    result.AudioURL,
			CoverURL:    result.Cover,
			Lyric:       result.Lyric,
			Mid:         result.ID,
			Duration:    result.Duration,
		}},
	}
}

// main 启动音乐点播插件并报告启动错误
func main() {
	instance := &musicPlugin{
		httpClient: http.DefaultClient,
		apiURL:     "https://cyapi.top/API/qq_music.php",
		apiKey:     "62ccfd8be755cc5850046044c6348d6cac5ef31bd5874c1352287facc06f94c4",
	}
	if err := plugin.Serve(instance); err != nil {
		slog.Error("音乐插件启动失败", "error", err)
		os.Exit(1)
	}
}
