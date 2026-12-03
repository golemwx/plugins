package bot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/MichaelKinsy/PiG/ai"
	"github.com/MichaelKinsy/PiG/coding"
	"github.com/MichaelKinsy/PiG/coding/extension"
	pigpolicy "github.com/golemwx/plugins/pig/policy"
	messagetype "github.com/golemwx/sdk/types/message"
)

const maxPersonaBytes = 64 * 1024

const agentBehaviorPrompt = `

## 插件能力约定
- 若这条消息不需要回应，最终只输出 NO_REPLY；插件不会发送这条内容。不要把 NO_REPLY 和正常回复放在一起。
- 用户要求稍后提醒、到点通知或创建闹钟时，必须调用 create_reminder 创建一次性提醒。私聊提醒在私聊中发送，群聊提醒在原群 @ 发起人；不能只口头答应。
- 用户要求取消或查看提醒时，调用 list_reminders 或 cancel_reminder；只能操作当前发起人的提醒。
- 对方明确要求“记住”一个长期偏好、称呼或约定时，用 append_memory 只写入当前会话，工具成功后才说记住了。需要回忆时先用 search_memory 或 read_memory，不把闲聊、临时提醒、密码或验证码写入长期记忆。群记忆对本群共享，不写入个人隐私。
- 当前消息带有引用内容时，引用摘要和引用附件编号会一起提供；最终文本回复及主动发送的媒体会引用该消息。需要理解图片或表情时，先调用 read_incoming_media；视频工具只提供封面，不能据此断言完整视频内容。不能根据哈希、文件大小或占位文字猜测。
- forward_incoming_media 可发送当前消息或引用消息中的图片、文件、视频、语音和微信表情；语音只支持转发已有语音，不生成语音。send_workspace_media 可发送 Agent 工作区内的图片、视频或文件，不接受工作区外路径。表情也可通过 MD5 原样发送。
- 表情图可以用来理解聊天。只有 read_incoming_media 明确提示可收藏，且表情以后值得复用时，才用 save_incoming_emoji 记录情绪、含义和适用场景；表情库在会话间共享，分析里不要写人名或聊天隐私。不要逐张收藏，也不要用其他工具绕过收藏策略。聊天中可搜索并发送合适的已收藏表情，不必每次都发。
- 用户要求撤回时，仅对当前会话中由你发送的消息使用 revoke_agent_message；不能撤回其他人的消息。
- 读取媒体失败时如实说明当前无法读取，不要猜测内容；媒体编号只在当前消息和引用消息这一轮有效。`

// newPiGRuntime 在插件数据目录下构造共享 PiG 服务和 Runtime
func newPiGRuntime(ctx context.Context, dataDir string) (*coding.AgentSessionServices, *coding.Runtime, error) {
	agentDir := filepath.Join(dataDir, "agent")
	projectTrusted := false
	resourceOptions := &coding.DefaultResourceLoaderOptions{
		CWD:                  agentDir,
		AgentDir:             agentDir,
		NoContextFiles:       true,
		NoThemes:             true,
		PackageCommandOutput: coding.PackageCommandOutputCapture,
	}
	services, err := coding.CreateAgentSessionServices(coding.CreateAgentSessionServicesOptions{
		CWD:                   agentDir,
		AgentDir:              agentDir,
		ProjectTrusted:        &projectTrusted,
		ModelRuntimeSignal:    ctx,
		ResourceLoaderOptions: resourceOptions,
	})
	if err != nil {
		return nil, nil, err
	}
	runtime, err := coding.NewRuntime(coding.RuntimeOptions{Services: services, AbortContext: ctx})
	if err != nil {
		services.Close()
		return nil, nil, err
	}
	return services, runtime, nil
}

// getAgentSession 恢复或创建会话并应用当前人格
func (instance *pigPlugin) getAgentSession(ctx context.Context, conversation string, isGroup bool, persona string) (*coding.Session, error) {
	instance.mu.RLock()
	session := instance.sessions[conversation]
	basePrompt := instance.basePrompts[conversation]
	dataDir := instance.dataDir
	runtime := instance.agentRuntime
	services := instance.services
	instance.mu.RUnlock()
	if runtime == nil || services == nil {
		return nil, errors.New("PiG Runtime 尚未就绪")
	}
	if session == nil {
		scope := &mediaScope{}
		model, err := configuredModel(services)
		if err != nil {
			return nil, err
		}
		sessionID := "golem-" + conversationHash(conversation)
		sessionDir := filepath.Join(dataDir, "agent", "sessions")
		cwd := filepath.Join(dataDir, "agent")
		options := coding.SessionStartOptions{
			Model:       model,
			SessionDir:  sessionDir,
			SessionID:   sessionID,
			CWDOverride: &cwd,
			ExtraTools:  instance.agentTools(scope, conversation, isGroup),
		}
		path, err := findSessionFileByID(sessionDir, sessionID)
		if err != nil {
			return nil, err
		}
		if path != "" {
			session, err = runtime.Open(path, options)
		} else {
			session, err = runtime.New(options)
		}
		if err != nil {
			return nil, fmt.Errorf("创建 PiG 会话: %w", err)
		}
		basePrompt = session.Agent().SystemPrompt()
		instance.mu.Lock()
		if instance.sessions == nil {
			instance.mu.Unlock()
			_ = session.Close()
			return nil, errors.New("插件正在卸载")
		}
		instance.sessions[conversation] = session
		instance.mediaScopes[conversation] = scope
		instance.basePrompts[conversation] = basePrompt
		instance.mu.Unlock()
	}
	if strings.TrimSpace(basePrompt) == "" {
		basePrompt = session.Agent().SystemPrompt()
	}
	session.Agent().SetSystemPrompt(joinPersonaPrompt(basePrompt, persona))
	return session, nil
}

// configuredModel 按 PiG 当前默认 Provider 和模型构造模型实例
func configuredModel(services *coding.AgentSessionServices) (*ai.Model, error) {
	settings := services.SettingsManager()
	provider := settings.GetDefaultProvider()
	modelID := settings.GetDefaultModel()
	if provider == "" || modelID == "" {
		return nil, nil
	}
	model, err := coding.BuildModel(provider+"/"+modelID, services)
	if err != nil {
		return nil, fmt.Errorf("PiG 默认模型 %s/%s 不可用: %w", provider, modelID, err)
	}
	return model, nil
}

// findSessionFileByID 在 PiG JSONL 文件中查找稳定会话 ID
func findSessionFileByID(sessionDir, sessionID string) (string, error) {
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(sessionDir, entry.Name())
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		line, readErr := bufio.NewReader(io.LimitReader(file, 64*1024)).ReadBytes('\n')
		closeErr := file.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", readErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		var header struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			continue
		}
		if header.ID == sessionID {
			return path, nil
		}
	}
	return "", nil
}

// loadPersona 验证并读取数据目录下的人格定义
func (instance *pigPlugin) loadPersona(personaID string) (string, error) {
	if !pigpolicy.ValidPersonaID(personaID) {
		return "", errors.New("人格 ID 格式无效")
	}
	instance.mu.RLock()
	root := filepath.Join(instance.dataDir, "personas")
	instance.mu.RUnlock()
	path := filepath.Join(root, personaID+".md")
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("读取人格 %q: %w", personaID, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxPersonaBytes {
		return "", errors.New("人格文件必须是小于 64 KiB 的普通文件")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(content) {
		return "", errors.New("人格文件不是有效的 UTF-8 文本")
	}
	return strings.TrimSpace(string(content)), nil
}

// joinPersonaPrompt 将人格指令追加到 PiG 基础系统提示
func joinPersonaPrompt(basePrompt, persona string) string {
	var prompt strings.Builder
	if strings.TrimSpace(basePrompt) != "" {
		prompt.WriteString(basePrompt)
	}
	if strings.TrimSpace(persona) != "" {
		if prompt.Len() > 0 {
			prompt.WriteString("\n\n## 当前人格与对话风格\n")
		}
		prompt.WriteString(persona)
	}
	prompt.WriteString(agentBehaviorPrompt)
	return prompt.String()
}

// projectExternalEvents 将尚未处理的外部消息追加到 PiG transcript
func (instance *pigPlugin) projectExternalEvents(ctx context.Context, store *conversationStore, session *coding.Session, conversation, excludeEventID string) error {
	records, err := store.ProjectableEvents(conversation, excludeEventID)
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := session.SendCustomMessage(ctx, extension.CustomMessageRef{
			CustomType: "golem_message",
			Content:    formatConversationRecord(record),
			Display:    false,
		}, &extension.SendMessageOptions{TriggerTurn: boolPointer(false)}); err != nil {
			return fmt.Errorf("投影事件 %s: %w", record.EventID, err)
		}
		if err := store.MarkProjected(conversation, record.EventID); err != nil {
			return err
		}
	}
	return nil
}

// formatConversationRecord 将持久化事件转换为模型可读的对话摘要
func formatConversationRecord(record conversationRecord) string {
	direction := "收到"
	if record.Direction == int32(messagetype.DirectionOutbound) {
		direction = "发送"
	}
	speaker := strings.TrimSpace(record.SenderName)
	if speaker == "" {
		speaker = record.SenderID
	}
	if speaker == "" {
		speaker = "未知成员"
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "[%s] %s：", direction, speaker)
	if record.Text != "" {
		builder.WriteString(record.Text)
	}
	for _, media := range record.Media {
		if builder.Len() > 0 {
			builder.WriteString(" ")
		}
		fmt.Fprintf(&builder, "[附件 %s", media.Kind)
		if media.Name != "" {
			fmt.Fprintf(&builder, "：%s", media.Name)
		}
		if media.Size > 0 {
			fmt.Fprintf(&builder, "，%d 字节", media.Size)
		}
		builder.WriteByte(']')
	}
	if builder.Len() == 0 {
		return "[消息载荷为空]"
	}
	return builder.String()
}

// boolPointer 返回指定布尔值的指针
func boolPointer(value bool) *bool {
	return &value
}
