package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/PiG/agent"
	"github.com/MichaelKinsy/PiG/ai"
	mediaops "github.com/golemwx/plugins/pig/media"
	pigpolicy "github.com/golemwx/plugins/pig/policy"
	cdntype "github.com/golemwx/sdk/types/cdn"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
)

const (
	// defaultMaxMediaBytes 控制默认 CDN 下载体积
	defaultMaxMediaBytes = mediaops.DefaultMaxBytes
	// mediaRequestTimeout 限制单次媒体 CDN 操作时间
	mediaRequestTimeout = 30 * time.Second
)

type mediaReference struct {
	mediaops.Reference
	message *messagetype.Message
	origin  string
}

// mediaTaskContext 限定工具可访问的当前消息和会话
type mediaTaskContext struct {
	conversation string               // 当前会话标识
	viewedEmojis map[string]struct{}  // 本轮已查看过的表情附件
	message      *messagetype.Message // 当前消息副本
}

// mediaScope 在单轮 Agent 调用期间提供当前媒体上下文
type mediaScope struct {
	mu      sync.RWMutex      // 保护当前消息引用
	current *mediaTaskContext // 当前 Agent 轮的消息
}

// pigAgentTool 将 PiG 工具接口连接到插件能力
type pigAgentTool struct {
	name        string                                                                // 模型调用名称
	label       string                                                                // 展示名称
	description string                                                                // 工具用途说明
	schema      ai.ToolSchema                                                         // JSON 参数结构
	execute     func(context.Context, json.RawMessage) (agent.AgentToolResult, error) // 工具执行函数
}

// Name 返回模型调用工具名称
func (tool *pigAgentTool) Name() string { return tool.name }

// Label 返回工具展示名称
func (tool *pigAgentTool) Label() string { return tool.label }

// Schema 返回工具参数结构
func (tool *pigAgentTool) Schema() ai.ToolSchema { return tool.schema }

// ExecutionMode 声明工具按顺序执行
func (tool *pigAgentTool) ExecutionMode() agent.ToolExecutionMode { return agent.ToolModeSequential }

// Execute 校验后执行当前工具
func (tool *pigAgentTool) Execute(ctx context.Context, _ string, params json.RawMessage, _ agent.ToolUpdateCallback) (agent.AgentToolResult, error) {
	return tool.execute(ctx, params)
}

// set 更新本轮 Agent 可访问的消息附件
func (scope *mediaScope) set(current *mediaTaskContext) {
	scope.mu.Lock()
	scope.current = current
	scope.mu.Unlock()
}

// get 返回当前消息附件上下文
func (scope *mediaScope) get() *mediaTaskContext {
	scope.mu.RLock()
	defer scope.mu.RUnlock()
	return scope.current
}

// makeMediaReferences 为当前消息附件生成轮内编号
func makeMediaReferences(incoming *messagetype.Message) []mediaReference {
	if incoming == nil {
		return nil
	}
	var references []mediaReference
	appendMessage := func(message *messagetype.Message, origin string) {
		if message == nil {
			return
		}
		appendReference := func(kind, name string, media *messagetype.Media) {
			if media == nil && (kind != "emoji" || incomingEmojiMD5(message.GetEmoji()) == "") {
				return
			}
			references = append(references, mediaReference{
				Reference: mediaops.Reference{
					ID:     fmt.Sprintf("%d", len(references)+1),
					Kind:   kind,
					Name:   name,
					Media:  media,
					Format: media.GetFormat(),
				},
				message: message,
				origin:  origin,
			})
		}
		if image := message.GetImage(); image != nil {
			appendReference("image", "", image.GetMedia())
		}
		if file := message.GetFile(); file != nil {
			appendReference("file", file.GetName(), file.GetMedia())
		}
		if video := message.GetVideo(); video != nil {
			appendReference("video", "", video.GetMedia())
		}
		if voice := message.GetVoice(); voice != nil {
			appendReference("voice", "", voice.GetMedia())
		}
		if emoji := message.GetEmoji(); emoji != nil {
			appendReference("emoji", "", emoji.GetMedia())
		}
	}
	appendMessage(incoming, "当前消息")
	appendMessage(incoming.GetQuote(), "引用消息")
	return references
}

// agentTools 创建媒体和会话记忆相关的 PiG 自定义工具
func (instance *pigPlugin) agentTools(scope *mediaScope, conversation string, isGroup bool) []agent.AgentTool {
	return []agent.AgentTool{
		newPigAgentTool("read_incoming_media", "读取消息附件", "按需读取当前消息或引用消息中的图片、表情、视频封面、语音识别文本或文件。media_id 只能使用本轮消息附件列表中的编号。", "media_id", func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				MediaID string `json:"media_id"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可读取的消息附件")), nil
			}
			return instance.readIncomingMedia(ctx, current, input.MediaID)
		}),
		newPigAgentTool("forward_incoming_media", "发送消息附件", "将当前消息或引用消息中的图片、文件、视频、语音或微信表情发送到当前会话。表情只需消息自带的 MD5，无需下载。", "media_id", func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				MediaID string `json:"media_id"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可转发的消息附件")), nil
			}
			messageID, err := instance.forwardIncomingMedia(ctx, current, input.MediaID)
			if err != nil {
				return toolError(err), nil
			}
			if messageID != 0 {
				return toolText(fmt.Sprintf("附件已发送，消息编号：%d", messageID)), nil
			}
			return toolText("附件已发送。"), nil
		}),
		newPigAgentToolWithProperties("send_workspace_media", "发送工作区媒体", "发送 Agent 工作区内的图片、视频或文件到当前会话。path 是相对于 Agent 工作区的路径；语音只能转发当前消息或引用消息中的原始语音。", map[string]any{
			"path": map[string]any{"type": "string", "description": "Agent 工作区内的相对文件路径"},
			"kind": map[string]any{"type": "string", "enum": []string{"image", "video", "file"}, "description": "媒体类型"},
		}, []string{"path", "kind"}, func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可发送媒体的会话")), nil
			}
			messageID, err := instance.sendWorkspaceMedia(ctx, current, input.Kind, input.Path)
			if err != nil {
				return toolError(err), nil
			}
			if messageID != 0 {
				return toolText(fmt.Sprintf("媒体已发送，消息编号：%d", messageID)), nil
			}
			return toolText("媒体已发送。"), nil
		}),
		newPigAgentToolWithProperties("revoke_agent_message", "撤回 PiG 消息", "撤回本会话中由 PiG 发送且仍可撤回的消息。省略 message_id 时撤回最近一条 PiG 消息；指定时只能使用引用消息 ID 或此前工具返回的 ID。", map[string]any{
			"message_id": map[string]any{"type": "string", "description": "可选的 PiG 出站消息编号；省略时撤回最近一条"},
		}, nil, func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				MessageID string `json:"message_id"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可撤回消息的会话上下文")), nil
			}
			if err := instance.revokeAgentMessage(ctx, current.conversation, input.MessageID); err != nil {
				return toolError(err), nil
			}
			return toolText("PiG 消息已撤回。"), nil
		}),
		newPigAgentTool("read_memory", "读取会话记忆", "读取当前会话专属的长期记忆和全局只读记忆。", "", func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct{}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			content, err := instance.readMemory(conversation, isGroup)
			if err != nil {
				return toolError(err), nil
			}
			return toolText(content), nil
		}),
		newPigAgentTool("search_memory", "搜索会话记忆", "在当前会话和全局只读记忆中搜索关键词。", "query", func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				Query string `json:"query"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			content, err := instance.searchMemory(conversation, isGroup, input.Query)
			if err != nil {
				return toolError(err), nil
			}
			return toolText(content), nil
		}),
		newPigAgentTool("append_memory", "追加会话记忆", "将简短事实追加到当前会话专属记忆；不能写入其他群或全局记忆。", "content", func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				Content string `json:"content"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			if err := instance.appendMemory(conversation, isGroup, input.Content); err != nil {
				return toolError(err), nil
			}
			return toolText("记忆已保存。"), nil
		}),
		newPigAgentToolWithProperties("save_incoming_emoji", "收藏当前表情", "仅在 read_incoming_media 返回可收藏时，记录本轮表情的微信标识、情绪、含义和使用场景。不保存图片。", map[string]any{
			"media_id": map[string]any{"type": "string", "description": "当前消息中的表情附件编号"},
			"emotion":  map[string]any{"type": "string", "description": "表情主要传达的情绪"},
			"meaning":  map[string]any{"type": "string", "description": "表情在当前语境中的含义"},
			"usage":    map[string]any{"type": "string", "description": "适合使用的聊天场景"},
		}, []string{"media_id", "emotion", "meaning", "usage"}, func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				MediaID string `json:"media_id"`
				Emotion string `json:"emotion"`
				Meaning string `json:"meaning"`
				Usage   string `json:"usage"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可保存的表情包")), nil
			}
			entry, err := instance.saveIncomingEmoji(ctx, current, input.MediaID, input.Emotion, input.Meaning, input.Usage)
			if err != nil {
				return toolError(err), nil
			}
			return toolText("表情已保存，编号：" + entry.ID), nil
		}),
		newPigAgentTool("search_saved_emojis", "搜索已保存表情", "按情绪、含义或使用场景搜索已保存的微信表情包。", "query", func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				Query string `json:"query"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			result, err := instance.searchSavedEmojis(ctx, input.Query)
			if err != nil {
				return toolError(err), nil
			}
			return toolText(result), nil
		}),
		newPigAgentTool("send_saved_emoji", "发送已保存表情", "将表情库中的微信表情包发送到当前会话。", "emoji_id", func(ctx context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				EmojiID string `json:"emoji_id"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可发送表情的会话")), nil
			}
			messageID, err := instance.sendSavedEmoji(ctx, current.conversation, input.EmojiID, replyQuote(current.message))
			if err != nil {
				return toolError(err), nil
			}
			if messageID != 0 {
				return toolText(fmt.Sprintf("表情已发送，消息编号：%d", messageID)), nil
			}
			return toolText("表情已发送。"), nil
		}),
		newPigAgentToolWithProperties("create_reminder", "创建一次性提醒", "在指定秒数后提醒当前发起人：私聊在私聊中发送，群聊在原群 @ 发起人。用户要求稍后提醒时必须使用此工具，不能只口头答应。", map[string]any{
			"delay_seconds": map[string]any{"type": "integer", "description": "距离提醒触发的秒数，最大一年"},
			"message":       map[string]any{"type": "string", "description": "到期时发送给用户的提醒内容"},
		}, []string{"delay_seconds", "message"}, func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				DelaySeconds int64  `json:"delay_seconds"`
				Message      string `json:"message"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可创建提醒的消息上下文")), nil
			}
			item, err := instance.createReminder(current.message, input.DelaySeconds, input.Message)
			if err != nil {
				return toolError(err), nil
			}
			destination := "私聊发送"
			if item.IsGroup {
				destination = "在原群 @ 你"
			}
			return toolText(fmt.Sprintf("提醒已创建，将于 %s %s。提醒编号：%s", item.DueAt.Local().Format("2006-01-02 15:04:05"), destination, item.ID)), nil
		}),
		newPigAgentTool("list_reminders", "查看提醒", "查看当前发起人的待办提醒和发送失败提醒。", "", func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct{}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可查看提醒的消息上下文")), nil
			}
			return toolText(instance.listReminders(current.message)), nil
		}),
		newPigAgentTool("cancel_reminder", "取消提醒", "取消当前发起人自己创建的提醒。", "reminder_id", func(_ context.Context, params json.RawMessage) (agent.AgentToolResult, error) {
			var input struct {
				ReminderID string `json:"reminder_id"`
			}
			if err := decodeToolParams(params, &input); err != nil {
				return toolError(err), nil
			}
			current := scope.get()
			if current == nil {
				return toolError(errors.New("当前没有可取消提醒的消息上下文")), nil
			}
			cancelled, err := instance.cancelReminder(current.message, input.ReminderID)
			if err != nil {
				return toolError(err), nil
			}
			if !cancelled {
				return toolError(errors.New("提醒不存在或不属于当前发起人")), nil
			}
			return toolText("提醒已取消。"), nil
		}),
	}
}

// newPigAgentTool 构造参数受限的 PiG 自定义工具
func newPigAgentTool(name, label, description, required string, execute func(context.Context, json.RawMessage) (agent.AgentToolResult, error)) agent.AgentTool {
	properties := map[string]any{}
	requiredNames := []string{}
	if required != "" {
		properties[required] = map[string]any{"type": "string", "description": required}
		requiredNames = append(requiredNames, required)
	}
	return newPigAgentToolWithProperties(name, label, description, properties, requiredNames, execute)
}

func newPigAgentToolWithProperties(name, label, description string, properties map[string]any, required []string, execute func(context.Context, json.RawMessage) (agent.AgentToolResult, error)) agent.AgentTool {
	return &pigAgentTool{
		name:        name,
		label:       label,
		description: description,
		schema: ai.ToolSchema{
			Name:        name,
			Description: description,
			Parameters: map[string]any{
				"type":                 "object",
				"properties":           properties,
				"required":             required,
				"additionalProperties": false,
			},
		},
		execute: execute,
	}
}

// decodeToolParams 严格解码工具参数并拒绝未知字段
func decodeToolParams(params json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(params))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("工具参数无效: %w", err)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("工具参数包含多余内容")
	}
	return nil
}

// toolText 创建成功的文本工具结果
func toolText(content string) agent.AgentToolResult {
	return agent.AgentToolResult{Content: []ai.ToolResultMessageContent{ai.TextContent{Text: content}}}
}

// toolError 创建供模型理解的工具错误结果
func toolError(err error) agent.AgentToolResult {
	return agent.AgentToolResult{Content: []ai.ToolResultMessageContent{ai.TextContent{Text: err.Error()}}, IsError: true}
}

// readIncomingMedia 按需下载并解析当前消息中的指定媒体
func (instance *pigPlugin) readIncomingMedia(ctx context.Context, current *mediaTaskContext, mediaID string) (agent.AgentToolResult, error) {
	reference, ok := findMediaReference(current.message, mediaID)
	if !ok {
		return toolError(errors.New("media_id 不属于当前消息")), nil
	}
	if reference.Kind == "voice" {
		if content := strings.TrimSpace(reference.message.GetVoice().GetContent()); content != "" {
			return toolText(content), nil
		}
		return toolError(errors.New("语音没有识别文本，当前 SDK 不支持插件读取语音原始音频")), nil
	}
	if reference.Kind == "video" {
		data, err := instance.downloadIncomingVideoCover(ctx, reference)
		if err != nil {
			return toolError(err), nil
		}
		label := reference.origin + "视频封面：" + reference.ID + "。只能根据封面判断，不能据此确认完整视频内容。"
		return agent.AgentToolResult{Content: []ai.ToolResultMessageContent{
			ai.TextContent{Text: label},
			ai.ImageContent{Data: base64.StdEncoding.EncodeToString(data), MimeType: mediaops.ImageMIMETypeFromData("", data)},
		}}, nil
	}
	if reference.Kind == "emoji" && reference.Media.GetFileID() == "" && reference.Media.GetAesKey() == "" &&
		incomingEmojiMD5(reference.message.GetEmoji()) != "" {
		return toolError(errors.New("该引用表情只包含微信 MD5，没有 CDN 地址和 AES Key，无法读取图片；可以按 MD5 转发，但不能据此判断表情内容")), nil
	}
	data, err := instance.downloadIncomingMedia(ctx, reference)
	if err != nil {
		return toolError(err), nil
	}
	if reference.Kind == "image" || reference.Kind == "emoji" {
		if len(data) == 0 {
			return toolError(errors.New("图片内容为空")), nil
		}
		label := reference.origin + "图片：" + reference.ID
		if reference.Kind == "emoji" {
			if current.viewedEmojis == nil {
				current.viewedEmojis = make(map[string]struct{})
			}
			current.viewedEmojis[reference.ID] = struct{}{}
			if instance.shouldSuggestEmojiCollection(ctx, current, reference) {
				label += "。此表情可收藏，值得复用时才记录。"
			} else {
				label += "。仅用于理解当前消息，不收藏。"
			}
		}
		return agent.AgentToolResult{Content: []ai.ToolResultMessageContent{
			ai.TextContent{Text: label},
			ai.ImageContent{Data: base64.StdEncoding.EncodeToString(data), MimeType: mediaops.ImageMIMETypeFromData(reference.Media.GetFormat(), data)},
		}}, nil
	}
	text, err := mediaops.ExtractText(reference.Reference, data)
	if err != nil {
		return toolError(err), nil
	}
	return toolText(text), nil
}

// findMediaReference 只接受当前消息附件列表中的编号
func findMediaReference(incoming *messagetype.Message, mediaID string) (mediaReference, bool) {
	for _, reference := range makeMediaReferences(incoming) {
		if reference.ID == mediaID {
			return reference, true
		}
	}
	return mediaReference{}, false
}

// downloadIncomingVideoCover 按需读取消息视频的封面图片
func (instance *pigPlugin) downloadIncomingVideoCover(ctx context.Context, reference mediaReference) ([]byte, error) {
	thumbnail := reference.message.GetVideo().GetThumb()
	thumbnailReference := mediaops.Reference{Kind: "image", Media: thumbnail}
	settingsSnapshot := pigpolicy.Clone(instance.Settings.Snapshot)
	maxBytes := settingsSnapshot.MaxMediaBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxMediaBytes
	}
	if err := mediaops.ValidateIncomingMedia(thumbnailReference, maxBytes, false); err != nil {
		return nil, err
	}
	if instance.CDN == nil {
		return nil, errors.New("CDN 下载能力未注入")
	}
	downloadContext, cancel := context.WithTimeout(ctx, mediaRequestTimeout)
	defer cancel()
	reader, err := instance.CDN.DownloadVideoCover(downloadContext, &cdntype.DownloadMetadata{Media: thumbnail})
	if err != nil {
		return nil, fmt.Errorf("下载视频封面失败: %w", err)
	}
	return readBoundedMedia(reader, maxBytes, "视频封面")
}

// downloadIncomingMedia 使用 CDN 能力下载受限大小的当前附件
func (instance *pigPlugin) downloadIncomingMedia(ctx context.Context, reference mediaReference) ([]byte, error) {
	settingsSnapshot := pigpolicy.Clone(instance.Settings.Snapshot)
	maxBytes := settingsSnapshot.MaxMediaBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxMediaBytes
	}
	directEmojiURL := reference.Kind == "emoji" && mediaops.IsEmojiCDNURL(reference.Media.GetFileID())
	if err := mediaops.ValidateIncomingMedia(reference.Reference, maxBytes, directEmojiURL); err != nil {
		return nil, err
	}
	downloadContext, cancel := context.WithTimeout(ctx, mediaRequestTimeout)
	defer cancel()
	if directEmojiURL {
		return mediaops.DownloadEmojiURL(downloadContext, reference.Media.GetFileID(), maxBytes, instance.emojiHTTPClient)
	}
	metadata := &cdntype.DownloadMetadata{Media: reference.Media}
	if instance.CDN == nil {
		return nil, errors.New("CDN 下载能力未注入")
	}
	var reader io.ReadCloser
	var err error
	switch reference.Kind {
	case "image", "emoji":
		reader, err = instance.CDN.DownloadImage(downloadContext, metadata)
	case "video":
		reader, err = instance.CDN.DownloadVideo(downloadContext, metadata)
	case "file":
		reader, err = instance.CDN.DownloadFile(downloadContext, metadata)
	case "voice":
		return nil, errors.New("当前 Golem SDK 未提供原始语音下载能力；可使用语音识别文本或转发原消息")
	default:
		return nil, errors.New("不支持的附件类型")
	}
	if err != nil {
		return nil, fmt.Errorf("下载附件失败: %w", err)
	}
	return readBoundedMedia(reader, maxBytes, "附件")
}

// readBoundedMedia 读取 CDN 响应并限制最大字节数
func readBoundedMedia(reader io.ReadCloser, maxBytes int64, label string) ([]byte, error) {
	if reader == nil {
		return nil, errors.New("CDN 返回空读取器")
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取%s失败: %w", label, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("下载%s超过 %d 字节限制", label, maxBytes)
	}
	return data, nil
}

// forwardIncomingMedia 将当前消息或引用消息中的媒体发回同一会话
func (instance *pigPlugin) forwardIncomingMedia(ctx context.Context, current *mediaTaskContext, mediaID string) (uint64, error) {
	reference, ok := findMediaReference(current.message, mediaID)
	if !ok {
		return 0, errors.New("media_id 不属于当前消息")
	}
	if reference.Kind == "emoji" {
		return instance.sendWechatEmoji(ctx, current.conversation, incomingEmojiMD5(reference.message.GetEmoji()), replyQuote(current.message))
	}
	if reference.Kind != "image" && reference.Kind != "file" && reference.Kind != "video" && reference.Kind != "voice" {
		return 0, errors.New("当前只支持发送图片、文件、视频、语音或微信表情")
	}
	if instance.Messages == nil {
		return 0, errors.New("消息发送能力未注入")
	}
	outgoing := proto.Clone(reference.message).(*messagetype.Message)
	outgoing.Direction = messagetype.DirectionOutbound
	outgoing.Sender = nil
	outgoing.Receiver = &contacttype.Contact{Username: current.conversation}
	outgoing.Member = nil
	outgoing.Content = ""
	outgoing.Raw = ""
	outgoing.Quote = replyQuote(current.message)
	if reference.Kind == "voice" {
		if outgoing.GetID() == 0 {
			return 0, errors.New("转发语音缺少原消息 ID")
		}
	} else {
		outgoing.ID = 0
	}
	receipt, err := instance.sendAgentMessage(ctx, current.conversation, outgoing)
	if err != nil {
		return 0, fmt.Errorf("发送%s失败: %w", reference.Kind, err)
	}
	if receipt == nil {
		return 0, nil
	}
	return receipt.GetID(), nil
}
