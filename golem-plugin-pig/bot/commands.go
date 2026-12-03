package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MichaelKinsy/PiG/coding"
	pigpolicy "github.com/golemwx/plugins/pig/policy"
	"github.com/golemwx/sdk/business/message"
	commandtype "github.com/golemwx/sdk/types/command"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// pigCommands 声明 Pig 管理命令入口
type pigCommands struct {
	Pig pigCommandGroup `cmd:"" name:"pig" scope:"owner" help:"PiG Agent 管理命令"` // 命令根节点
}

// pigCommandGroup 按功能分组管理命令
type pigCommandGroup struct {
	Status  pigStatusCommand  `cmd:"" name:"status" scope:"owner" help:"查看 PiG 运行状态"`         // 运行状态命令
	Policy  pigPolicyCommands `cmd:"" name:"policy" scope:"owner" help:"管理群聊回复策略"`            // 群聊策略命令
	Mention pigMentionCommand `cmd:"" name:"mention" scope:"owner" help:"管理点名名称"`             // 点名名称命令
	Persona pigPersonaCommand `cmd:"" name:"persona" scope:"owner" help:"管理 Agent 人格"`        // 人格管理命令
	Memory  pigMemoryCommand  `cmd:"" name:"memory" scope:"owner" help:"重置会话 transcript 与记忆"` // 记忆重置命令
}

// pigStatusCommand 查看插件运行状态
type pigStatusCommand struct{}

// Run 回复 PiG Runtime、模型和策略状态
func (pigStatusCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	settingsSnapshot := pigpolicy.Clone(instance.Settings.Snapshot)
	instance.mu.RLock()
	runtimeReady := instance.agentRuntime != nil
	services := instance.services
	intentReady := pigpolicy.NewSystemOneClassifier(settingsSnapshot.SystemOne).Configured()
	instance.mu.RUnlock()
	model := "未配置"
	if services != nil {
		provider := services.SettingsManager().GetDefaultProvider()
		modelID := services.SettingsManager().GetDefaultModel()
		if provider != "" && modelID != "" {
			model = provider + "/" + modelID
		}
	}
	text := fmt.Sprintf("PiG Runtime: %s\n模型: %s\nSystemOne: %s\n群聊默认概率: %d%%\n私聊自动回复: %t",
		statusText(runtimeReady), model, statusText(intentReady), settingsSnapshot.DefaultGroup.Probability, settingsSnapshot.PrivateEnabled)
	return instance.replyCommand(ctx, invocation, text)
}

// pigPolicyCommands 提供群聊策略查看和修改命令
type pigPolicyCommands struct {
	Show        pigPolicyShowCommand        `cmd:"" name:"show" scope:"owner" help:"查看策略"`           // 查询当前策略
	Probability pigPolicyProbabilityCommand `cmd:"" name:"probability" scope:"owner" help:"设置回复概率"`  // 修改群聊概率
	Intent      pigPolicyIntentCommand      `cmd:"" name:"intent" scope:"owner" help:"启用或关闭意图识别"`    // 修改意图策略
	Emoji       pigPolicyEmojiCommand       `cmd:"" name:"emoji" scope:"owner" help:"查看或设置全局表情收藏范围"` // 修改表情来源
}

// pigPolicyEmojiCommand 查看或修改所有会话共用的表情收藏范围
type pigPolicyEmojiCommand struct {
	Scope string `arg:"" optional:"" default:"show" enum:"show,owner_private,private,all,off" name:"scope" help:"查看，或设置为管理员私聊、所有私聊、所有会话或关闭"` // 全局收藏范围
}

// Run 只允许宿主管理员读取或变更收藏策略
func (command pigPolicyEmojiCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	if command.Scope == "show" {
		return instance.replyCommand(ctx, invocation, "全局表情收藏范围："+instance.Settings.Snapshot.CollectionScope())
	}
	if err := instance.Settings.Update(ctx, func(candidate *pigpolicy.Config) error {
		candidate.EmojiCollection = command.Scope
		return nil
	}); err != nil {
		return err
	}
	return instance.replyCommand(ctx, invocation, "全局表情收藏范围已设为："+command.Scope)
}

// pigPolicyShowCommand 保存策略查询参数
type pigPolicyShowCommand struct {
	Group string `arg:"" optional:"" name:"group" help:"群标识；省略时查看全局默认或当前群"` // 可选群标识
}

// Run 回复当前群或指定群的策略配置
func (command pigPolicyShowCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	groupID, isGroup, global := commandTarget(invocation, command.Group)
	settingsSnapshot := pigpolicy.Clone(instance.Settings.Snapshot)
	policy := settingsSnapshot.DefaultGroup
	label := "全局默认"
	if !global {
		policy = settingsSnapshot.ForGroup(groupID)
		label = "群 " + groupID
		if _, exists := settingsSnapshot.Groups[groupID]; !exists {
			label += "（继承默认）"
		}
	}
	intentState := "关闭"
	if policy.IntentEnabled {
		intentState = "开启"
	}
	persona := policy.Persona
	if !isGroup {
		persona = "default"
	}
	return instance.replyCommand(ctx, invocation, fmt.Sprintf("%s\n概率: %d%%\nSystemOne 意图识别: %s\n人格: %s", label, policy.Probability, intentState, persona))
}

// pigPolicyProbabilityCommand 保存群聊概率修改参数
type pigPolicyProbabilityCommand struct {
	Value int    `arg:"" name:"probability" help:"0 到 100 的回复概率"`             // 回复概率
	Group string `arg:"" optional:"" name:"group" help:"可选群标识；省略时使用当前群或全局默认"` // 可选群标识
}

// Run 更新当前群、指定群或全局默认概率
func (command pigPolicyProbabilityCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	if command.Value < 0 || command.Value > 100 {
		return status.Error(codes.InvalidArgument, "回复概率必须在 0 到 100 之间")
	}
	groupID, isGroup, global := commandTarget(invocation, command.Group)
	err := instance.Settings.Update(ctx, func(candidate *pigpolicy.Config) error {
		if global || !isGroup {
			candidate.DefaultGroup.Probability = command.Value
			return nil
		}
		policy := candidate.ForGroup(groupID)
		policy.Probability = command.Value
		candidate.Groups[groupID] = policy
		return nil
	})
	if err != nil {
		return err
	}
	return instance.replyCommand(ctx, invocation, fmt.Sprintf("回复概率已设为 %d%%。", command.Value))
}

// pigPolicyIntentCommand 保存意图识别开关参数
type pigPolicyIntentCommand struct {
	State string `arg:"" enum:"on,off" name:"state" help:"on 或 off"`          // 意图识别开关
	Group string `arg:"" optional:"" name:"group" help:"可选群标识；省略时使用当前群或全局默认"` // 可选群标识
}

// Run 更新当前群、指定群或全局意图识别开关
func (command pigPolicyIntentCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	groupID, isGroup, global := commandTarget(invocation, command.Group)
	enabled := command.State == "on"
	err := instance.Settings.Update(ctx, func(candidate *pigpolicy.Config) error {
		if global || !isGroup {
			candidate.DefaultGroup.IntentEnabled = enabled
			return nil
		}
		policy := candidate.ForGroup(groupID)
		policy.IntentEnabled = enabled
		candidate.Groups[groupID] = policy
		return nil
	})
	if err != nil {
		return err
	}
	return instance.replyCommand(ctx, invocation, fmt.Sprintf("SystemOne 意图识别已%s。", map[bool]string{true: "开启", false: "关闭"}[enabled]))
}

// pigMentionCommand 保存点名名称修改参数
type pigMentionCommand struct {
	Names []string `arg:"" optional:"" name:"name" help:"名称列表；省略时查看，传 clear 清空"` // 点名名称列表
}

// Run 查询或更新机器人点名名称
func (command pigMentionCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	if len(command.Names) == 0 {
		settingsSnapshot := pigpolicy.Clone(instance.Settings.Snapshot)
		if len(settingsSnapshot.MentionNames) == 0 {
			instance.mu.RLock()
			nickname := instance.selfNickname
			instance.mu.RUnlock()
			if nickname == "" {
				nickname = "未配置"
			}
			return instance.replyCommand(ctx, invocation, "点名名称使用机器人昵称回退："+nickname)
		}
		return instance.replyCommand(ctx, invocation, "点名名称："+strings.Join(settingsSnapshot.MentionNames, "、"))
	}
	names := command.Names
	if len(names) == 1 && strings.EqualFold(names[0], "clear") {
		names = []string{}
	}
	err := instance.Settings.Update(ctx, func(candidate *pigpolicy.Config) error {
		candidate.MentionNames = append([]string(nil), names...)
		return nil
	})
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return instance.replyCommand(ctx, invocation, "点名名称已清空，将回退到机器人昵称。")
	}
	return instance.replyCommand(ctx, invocation, "点名名称已更新："+strings.Join(names, "、"))
}

// pigPersonaCommand 提供人格列举和切换命令
type pigPersonaCommand struct {
	List pigPersonaListCommand `cmd:"" name:"list" scope:"owner" help:"列出可用人格"`  // 列举人格
	Use  pigPersonaUseCommand  `cmd:"" name:"use" scope:"owner" help:"切换全局或群人格"` // 切换人格
}

// pigPersonaListCommand 列举可用人格文件
type pigPersonaListCommand struct{}

// Run 返回数据目录中通过校验的人格 ID
func (pigPersonaListCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	instance.mu.RLock()
	dir := filepath.Join(instance.dataDir, "personas")
	instance.mu.RUnlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var personas []string
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".md")
		if pigpolicy.ValidPersonaID(id) {
			personas = append(personas, id)
		}
	}
	sort.Strings(personas)
	return instance.replyCommand(ctx, invocation, "可用人格："+strings.Join(personas, "、"))
}

// pigPersonaUseCommand 保存人格切换参数
type pigPersonaUseCommand struct {
	ID    string `arg:"" name:"persona-id" help:"人格 ID"`                      // 人格标识
	Group string `arg:"" optional:"" name:"group" help:"可选群标识；省略时使用当前群或全局默认"` // 可选群标识
}

// Run 更新当前群、指定群或全局默认人格
func (command pigPersonaUseCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	if _, err := instance.loadPersona(command.ID); err != nil {
		return err
	}
	groupID, isGroup, global := commandTarget(invocation, command.Group)
	err := instance.Settings.Update(ctx, func(candidate *pigpolicy.Config) error {
		if global || !isGroup {
			candidate.DefaultGroup.Persona = command.ID
			return nil
		}
		policy := candidate.ForGroup(groupID)
		policy.Persona = command.ID
		candidate.Groups[groupID] = policy
		return nil
	})
	if err != nil {
		return err
	}
	return instance.replyCommand(ctx, invocation, fmt.Sprintf("人格已切换为 %q；从下一条消息开始生效。", command.ID))
}

// pigMemoryCommand 提供会话记忆维护命令
type pigMemoryCommand struct {
	Reset pigMemoryResetCommand `cmd:"" name:"reset" scope:"owner" help:"重置会话记录和长期记忆"` // 重置会话
}

// pigMemoryResetCommand 保存记忆重置参数
type pigMemoryResetCommand struct {
	Target  string `arg:"" optional:"" name:"group-id|all" help:"群标识或 all；省略时使用当前群"` // 群标识或 all
	Confirm string `arg:"" optional:"" name:"confirm" help:"清空全部数据时必须填写 confirm"`    // 全量重置确认值
}

// Run 清除指定会话或全部会话的 transcript 和记忆
func (command pigMemoryResetCommand) Run(ctx context.Context, instance *pigPlugin, invocation *commandtype.Invocation) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	if command.Target == "all" {
		if command.Confirm != "confirm" {
			return status.Error(codes.InvalidArgument, "重置全部会话必须使用 /pig memory reset all confirm")
		}
		if err := instance.resetAllConversations(); err != nil {
			return err
		}
		return instance.replyCommand(ctx, invocation, "所有 PiG transcript 和长期记忆已清理。")
	}
	conversation, isGroup := commandTargetConversation(invocation, command.Target)
	if conversation == "" {
		return status.Error(codes.InvalidArgument, "无法确定待重置会话；请提供群标识")
	}
	if err := instance.resetConversation(conversation, isGroup); err != nil {
		return err
	}
	return instance.replyCommand(ctx, invocation, fmt.Sprintf("会话 %s 的 PiG transcript 和长期记忆已清理。", conversation))
}

// requireOwner 拒绝非宿主管理员执行管理命令
func requireOwner(invocation *commandtype.Invocation) error {
	if invocation == nil || !invocation.GetOwner() {
		return status.Error(codes.PermissionDenied, "仅宿主管理员可以执行 /pig 命令")
	}
	return nil
}

// replyCommand 向当前命令所在会话发送管理结果
func (instance *pigPlugin) replyCommand(ctx context.Context, invocation *commandtype.Invocation, content string) error {
	if err := requireOwner(invocation); err != nil {
		return err
	}
	conversation, _ := conversationFor(invocation.GetMessage())
	if conversation == "" {
		return status.Error(codes.InvalidArgument, "无法确定命令回复会话")
	}
	_, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type: &message.TypeText, Direction: messagetype.DirectionOutbound,
		Receiver: &contacttype.Contact{Username: conversation},
		Data:     &messagetype.Message_Text{Text: &messagetype.Text{Content: content}},
	})
	return err
}

// commandTarget 解析群内目标或私聊中的全局默认策略目标
func commandTarget(invocation *commandtype.Invocation, explicit string) (string, bool, bool) {
	if explicit != "" {
		return explicit, true, false
	}
	conversation, isGroup := conversationFor(invocation.GetMessage())
	if isGroup {
		return conversation, true, false
	}
	return "", false, true
}

// commandTargetConversation 解析当前会话或显式指定的群标识
func commandTargetConversation(invocation *commandtype.Invocation, explicit string) (string, bool) {
	if explicit != "" {
		return explicit, true
	}
	return conversationFor(invocation.GetMessage())
}

// statusText 将可用状态转换为命令展示文本
func statusText(ready bool) string {
	if ready {
		return "可用"
	}
	return "未配置或不可用"
}

// resetConversation 关闭并清除单个会话的历史和长期记忆
func (instance *pigPlugin) resetConversation(conversation string, isGroup bool) error {
	instance.resetMu.Lock()
	defer instance.resetMu.Unlock()
	instance.mu.Lock()
	if instance.conversationEpoch == nil {
		instance.conversationEpoch = make(map[string]uint64)
	}
	instance.conversationEpoch[conversation]++
	instance.mu.Unlock()
	lock := instance.conversationLock(conversation)
	lock.Lock()
	defer lock.Unlock()
	instance.mu.Lock()
	session := instance.sessions[conversation]
	delete(instance.sessions, conversation)
	delete(instance.basePrompts, conversation)
	delete(instance.mediaScopes, conversation)
	dataDir := instance.dataDir
	store := instance.store
	instance.mu.Unlock()
	path := ""
	if session != nil {
		path = session.Path()
		if err := session.Close(); err != nil {
			return err
		}
	} else {
		var err error
		path, err = findSessionFileByID(filepath.Join(dataDir, "agent", "sessions"), "golem-"+conversationHash(conversation))
		if err != nil {
			return err
		}
	}
	if path != "" {
		if err := removeWithin(filepath.Join(dataDir, "agent", "sessions"), path); err != nil {
			return err
		}
	}
	if store != nil {
		if err := store.ResetConversation(conversation); err != nil {
			return err
		}
	}
	return instance.resetMemory(conversation, isGroup)
}

// resetAllConversations 关闭并清除所有 Agent transcript 和记忆文件
func (instance *pigPlugin) resetAllConversations() error {
	instance.resetMu.Lock()
	defer instance.resetMu.Unlock()
	instance.mu.Lock()
	instance.resetEpoch++
	sessions := instance.sessions
	instance.sessions = make(map[string]*coding.Session)
	instance.basePrompts = make(map[string]string)
	instance.mediaScopes = make(map[string]*mediaScope)
	clear(instance.conversationEpoch)
	dataDir := instance.dataDir
	store := instance.store
	instance.mu.Unlock()
	var resetErrors []error
	sessionDir := filepath.Join(dataDir, "agent", "sessions")
	for _, session := range sessions {
		if session == nil {
			continue
		}
		path := session.Path()
		resetErrors = append(resetErrors, session.Close())
		if path != "" {
			resetErrors = append(resetErrors, removeWithin(sessionDir, path))
		}
	}
	resetErrors = append(resetErrors, removeRegularFiles(sessionDir))
	if store != nil {
		resetErrors = append(resetErrors, store.ResetAll())
	}
	resetErrors = append(resetErrors, instance.resetAllMemory())
	return errors.Join(resetErrors...)
}

// removeWithin 仅删除目标根目录内部的文件
func removeWithin(root, path string) error {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(absoluteRoot, absolutePath)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("拒绝删除数据目录之外的文件")
	}
	if err := os.Remove(absolutePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// removeRegularFiles 删除目录下的普通文件和符号链接
func removeRegularFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var removeErrors []error
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		removeErrors = append(removeErrors, os.Remove(filepath.Join(dir, entry.Name())))
	}
	return errors.Join(removeErrors...)
}
