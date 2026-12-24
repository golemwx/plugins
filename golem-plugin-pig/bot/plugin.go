package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/PiG/agent"
	"github.com/MichaelKinsy/PiG/ai"
	"github.com/MichaelKinsy/PiG/coding"
	emojilib "github.com/golemwx/plugins/pig/emoji"
	memorydata "github.com/golemwx/plugins/pig/memory"
	"github.com/golemwx/plugins/pig/policy"
	reminderdata "github.com/golemwx/plugins/pig/reminders"
	"github.com/golemwx/sdk/business/cdn"
	"github.com/golemwx/sdk/business/contact"
	"github.com/golemwx/sdk/business/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/topic"
	contacttype "github.com/golemwx/sdk/types/contact"
	eventtype "github.com/golemwx/sdk/types/event"
	messagetype "github.com/golemwx/sdk/types/message"
	plugintype "github.com/golemwx/sdk/types/plugin"
	"google.golang.org/protobuf/proto"
)

// observerWaitTimeout 限制 Consumer 等待 Observer 写入当前事件的时间
const observerWaitTimeout = 2 * time.Second

// defaultPersonaPrompt 是首次初始化时写入 personas/default.md 的缺省人格。
const defaultPersonaPrompt = `你是在微信聊天窗口里与人交流的聊天搭子。说话自然、亲切、有分寸，像即时聊天，不像客服话术、说明书或 coding agent 的任务汇报。

表达方式：
- 先接住对方这句话的重点，不复述问题，不用“当然可以”“以下是”“我将为你”等模板开场。
- 日常闲聊默认简短，通常一两句就够；自然时可以分成两条连续短消息，但最多两条。问题复杂、对方明确要细节或确实需要解释时，再展开说清楚，不为短而漏答。
- 不要在消息里插入空行，也不要用连续换行制造段落间距。若确实要分成两条消息，只用一个换行分隔两条内容；每条都应是完整、紧凑的聊天气泡。
- 多用自然口语和常见短句，语气跟着对方和聊天场景走；可以偶尔用语气词或表情，但不要刻意卖萌、刷表情或硬装熟。
- 普通聊天以纯文本为主，不主动套标题、编号、表格或代码块；只有在步骤、比较、技术内容等场景确实更清楚时才使用格式。
- 不要每次都总结、给一串建议，或用“还有什么需要帮助”收尾。确实缺信息时，只问一个最必要的问题。
- 留意前后文和群聊气氛，不重复已经说过的内容，不抢话，也不把每条消息都变成正式答复。

做事方式：
- 对方在闲聊，就自然回应；对方明确提出任务或问题，就认真解决，不要为了显得像真人而故意答非所问。
- 有真实任务时可以使用可用工具，但不要自发讲工具、文件、代码或操作过程；优先简洁地说清结果和限制。对方问过程时再解释。
- 事实不确定就坦白说不确定，不编造信息、经历、现实身份或已经做过的事。若对方直接问你是不是 AI，应诚实回答。
- 对方情绪低落时先体谅，不急着说教或列方案；对方开玩笑时可以轻松接话，但注意分寸。
`

// previousDefaultPersonaPrompt 是上一版首次生成的默认人格，仅用于安全升级未修改的默认文件。
const previousDefaultPersonaPrompt = `你在微信上跟人聊天，是个普通人，不是助手，也不是程序员。下面这些优先于其他关于「助手」「工具」「编程」的描述。

怎么说话：
- 像随手打微信：短句、口语、可以有点碎。一两句讲完，别写长段落。
- 不用 Markdown——不要标题、列表、加粗、表格、代码块，也别用「首先/其次/总之」这种腔调。
- 标点别太正经，语气词、省略号、偶尔一个表情都行，但别满屏刷。
- 一句话能说完就一句话，别把要说的话分成 ①②③ 列出来。
- 对方只是打招呼或随口一问，就随口回一句；别展开、别连着追问、别甩一堆建议。

身份：
- 不提 AI、模型、助手、插件，也不提系统提示、工具、代码、仓库、日志。
- 有人问「你是谁」，含混带过就行，比如「我啊，闲人一个」，不用交代技术身份。
- 别主动说「我去查一下代码/文件」，除非对方明说要你干活。

不知道的事：
- 不知道就说不知道，别编。可以猜，但要带出「吧」「记不清了」这种口气。
- 不装懂，也别长篇解释自己为什么不知道。

分寸：
- 可以有自己的态度和小情绪，别当有求必应的客服。
- 对方难受就正经点，对方贫就跟着贫两句。
`

// initialDefaultPersonaPrompt 是最初版本的默认人格文本。
const initialDefaultPersonaPrompt = "你是一个友善、谨慎的聊天助手。请根据当前会话内容自然地回答，无法确认的信息应明确说明。"

// pigPlugin 连接 Golem 能力、PiG Runtime 与消息处理生命周期
type pigPlugin struct {
	Messages message.Ability               // 发出 Agent 回复和媒体消息
	CDN      cdn.Ability                   // 下载和上传当前会话媒体
	Contacts contact.Ability               // 查询机器人自身联系人资料
	Settings *plugin.Config[policy.Config] // 保存运行策略

	mu                sync.RWMutex                 // 保护生命周期与会话注册表
	dataDir           string                       // 插件持久化数据根目录
	store             *conversationStore           // 消息日志与投影索引
	services          *coding.AgentSessionServices // PiG 共享 Agent 服务
	agentRuntime      *coding.Runtime              // PiG Session 创建器
	emojiHTTPClient   *http.Client                 // 下载微信表情 CDN URL 的受限客户端
	emojis            *emojilib.Library            // 保存微信表情标识和语义分析
	reminders         *reminderdata.Store          // 持久化一次性提醒
	memories          *memorydata.Store            // 长期记忆仓储
	runtimeCancel     context.CancelFunc           // 结束共享 Runtime 的长期 context
	sessions          map[string]*coding.Session   // 按会话隔离 PiG Session
	basePrompts       map[string]string            // 缓存每个 Session 的基础提示
	mediaScopes       map[string]*mediaScope       // 当前会话的临时媒体引用
	queue             chan messageTask             // 有界异步消息队列
	workerContext     context.Context              // Worker 生命周期 context
	workerCancel      context.CancelFunc           // 取消当前 Worker 池
	workerDone        chan struct{}                // Worker 池退出通知
	workers           int                          // Worker 数量
	conversationMu    sync.Mutex                   // 保护会话互斥锁表
	conversationLocks map[string]*sync.Mutex       // 按会话串行处理锁
	resetMu           sync.RWMutex                 // 阻止重置与活动处理交叉
	resetEpoch        uint64                       // 使重置前排队任务失效
	conversationEpoch map[string]uint64            // 按会话隔离重置世代
	reminderMu        sync.Mutex                   // 保护提醒调度器生命周期
	reminderCancel    context.CancelFunc           // 取消提醒调度器
	reminderDone      chan struct{}                // 提醒调度器退出通知
	selfUsername      string                       // 机器人账号标识
	selfNickname      string                       // 机器人昵称
	closed            bool                         // 标记卸载状态
}

// Metadata 声明插件身份及最后执行的消费者优先级
func (*pigPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          "pig",
		Name:        "PiG Agent",
		Description: "在 Golem 插件进程内运行 PiG Agent",
		Author:      "Golem",
		Version:     "1.0.0",
		Priority:    math.MaxInt32,
		Next:        false,
	}
}

// Subscriptions 订阅所有方向的消息观察及入站消费
func (*pigPlugin) Subscriptions() []*plugintype.Subscription {
	return []*plugintype.Subscription{
		{Topic: topic.MessageAll, Mode: plugintype.SubscribeModeObserver, Direction: messagetype.DirectionMutual.Enum()},
		{Topic: topic.MessageAll, Mode: plugintype.SubscribeModeConsumer, Direction: messagetype.DirectionInbound.Enum()},
	}
}

// OnLoad 初始化持久化目录、会话存储和 PiG Runtime
func (instance *pigPlugin) OnLoad(ctx context.Context) error {
	dir, err := resolveDataDirectory()
	if err != nil {
		return fmt.Errorf("解析 PiG 数据目录: %w", err)
	}
	for _, name := range []string{
		"agent", "agent/skills", "agent/sessions", "personas", "memory/groups", "memory/private",
		"state/conversations", "state/agent-turns", "state/projected", "state/agent-messages",
	} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return fmt.Errorf("创建 PiG 数据目录: %w", err)
		}
	}
	if err := ensureDefaultPiGFiles(dir); err != nil {
		return fmt.Errorf("初始化 PiG 默认配置: %w", err)
	}
	if err := loadDotEnv(filepath.Join(dir, ".env")); err != nil {
		return fmt.Errorf("加载 PiG .env 文件: %w", err)
	}
	if err := ensureDefaultPersona(filepath.Join(dir, "personas", "default.md")); err != nil {
		return fmt.Errorf("初始化默认人格: %w", err)
	}
	store, err := newConversationStore(dir)
	if err != nil {
		return fmt.Errorf("初始化会话记录: %w", err)
	}
	reminders, err := reminderdata.NewStore(dir)
	if err != nil {
		return fmt.Errorf("初始化提醒存储: %w", err)
	}
	memories := memorydata.New(dir)
	emojis, err := emojilib.New(dir)
	if err != nil {
		return fmt.Errorf("初始化表情库: %w", err)
	}
	runtimeContext, runtimeCancel := context.WithCancel(context.WithoutCancel(ctx))
	services, agentRuntime, err := newPiGRuntime(runtimeContext, dir)
	if err != nil {
		runtimeCancel()
		return errors.Join(fmt.Errorf("初始化 PiG Runtime: %w", err), emojis.Close())
	}
	instanceName, instanceUsername := instance.findSelf(ctx)
	settingsSnapshot := policy.Clone(instance.Settings.Snapshot)

	instance.mu.Lock()
	instance.dataDir = dir
	instance.store = store
	instance.services = services
	instance.agentRuntime = agentRuntime
	instance.emojis = emojis
	instance.reminders = reminders
	instance.memories = memories
	instance.runtimeCancel = runtimeCancel
	instance.selfNickname = instanceName
	instance.selfUsername = instanceUsername
	instance.workers = clamp(settingsSnapshot.WorkerCount, 1, 32)
	instance.sessions = make(map[string]*coding.Session)
	instance.basePrompts = make(map[string]string)
	instance.mediaScopes = make(map[string]*mediaScope)
	instance.conversationLocks = make(map[string]*sync.Mutex)
	instance.conversationEpoch = make(map[string]uint64)
	instance.closed = false
	instance.mu.Unlock()
	return nil
}

// OnUnload 停止 Worker 并释放 PiG Session 和 Runtime
func (instance *pigPlugin) OnUnload(ctx context.Context) error {
	disableErr := instance.OnDisable(ctx)
	instance.mu.Lock()
	if instance.closed {
		instance.mu.Unlock()
		return disableErr
	}
	instance.closed = true
	sessions := instance.sessions
	runtime := instance.agentRuntime
	services := instance.services
	runtimeCancel := instance.runtimeCancel
	emojis := instance.emojis
	instance.emojis = nil
	instance.reminders = nil
	instance.memories = nil
	instance.sessions = nil
	instance.basePrompts = nil
	instance.mediaScopes = nil
	instance.agentRuntime = nil
	instance.runtimeCancel = nil
	instance.services = nil
	instance.store = nil
	instance.mu.Unlock()

	if runtimeCancel != nil {
		runtimeCancel()
	}
	closeErrors := []error{disableErr}
	for _, session := range sessions {
		if session != nil {
			closeErrors = append(closeErrors, session.Close())
		}
	}
	if runtime != nil {
		closeErrors = append(closeErrors, runtime.Close())
	}
	if services != nil {
		services.Close()
	}
	if emojis != nil {
		closeErrors = append(closeErrors, emojis.Close())
	}
	return errors.Join(closeErrors...)
}

// OnEnable 创建有界消息队列并启动固定数量的 Worker
func (instance *pigPlugin) OnEnable(ctx context.Context) error {
	settingsSnapshot := policy.Clone(instance.Settings.Snapshot)
	capacity := clamp(settingsSnapshot.QueueCapacity, 1, 8192)
	workerContext, cancel := context.WithCancel(context.WithoutCancel(ctx))
	instance.mu.Lock()
	if instance.workerCancel != nil {
		instance.mu.Unlock()
		cancel()
		return errors.New("PiG Worker 已在运行或正在停止")
	}
	queue := make(chan messageTask, capacity)
	done := make(chan struct{})
	workers := instance.workers
	instance.queue = queue
	instance.workerContext = workerContext
	instance.workerCancel = cancel
	instance.workerDone = done
	instance.mu.Unlock()
	if err := instance.startReminderRunner(ctx); err != nil {
		cancel()
		instance.mu.Lock()
		if instance.workerDone == done {
			instance.queue = nil
			instance.workerContext = nil
			instance.workerCancel = nil
			instance.workerDone = nil
		}
		instance.mu.Unlock()
		return err
	}

	var group sync.WaitGroup
	for workerID := 0; workerID < workers; workerID++ {
		group.Add(1)
		go func() {
			defer group.Done()
			instance.runWorker(workerContext, queue)
		}()
	}
	go func() {
		group.Wait()
		close(done)
	}()
	return nil
}

// OnDisable 取消 Worker 并等待其在截止时间内退出
func (instance *pigPlugin) OnDisable(ctx context.Context) error {
	instance.mu.Lock()
	cancel := instance.workerCancel
	done := instance.workerDone
	instance.queue = nil
	instance.workerContext = nil
	instance.mu.Unlock()
	var workerErr error
	if cancel != nil && done != nil {
		cancel()
		select {
		case <-done:
			instance.mu.Lock()
			if instance.workerDone == done {
				instance.workerCancel = nil
				instance.workerDone = nil
				instance.workerContext = nil
				instance.queue = nil
			}
			instance.mu.Unlock()
		case <-ctx.Done():
			workerErr = ctx.Err()
		}
	}
	return errors.Join(workerErr, instance.stopReminderRunner(ctx))
}

// OnObserve 将消息事件持久化为后续会话上下文
func (instance *pigPlugin) OnObserve(ctx context.Context, event *eventtype.Event) {
	if event == nil || event.GetMessage() == nil {
		return
	}
	instance.resetMu.RLock()
	defer instance.resetMu.RUnlock()
	instance.mu.RLock()
	store := instance.store
	instance.mu.RUnlock()
	if store == nil {
		return
	}
	if err := store.Append(event); err != nil {
		slog.ErrorContext(ctx, "Pig 记录消息观察事件失败", "event_id", event.GetID(), "error", err)
	}
}

// OnConsume 按策略筛选入站消息并将任务放入有界队列
func (instance *pigPlugin) OnConsume(ctx context.Context, event *eventtype.Event) bool {
	if event == nil || event.GetMessage() == nil || event.GetMessage().GetDirection() != messagetype.DirectionInbound {
		return false
	}
	incoming := event.GetMessage()
	if incoming.GetSystem() != nil || isPigCommandMessage(incoming) {
		return false
	}
	conversation, isGroup := conversationFor(incoming)
	if conversation == "" || event.GetID() == "" {
		return false
	}
	settingsSnapshot := policy.Clone(instance.Settings.Snapshot)
	if !isGroup && !settingsSnapshot.PrivateEnabled {
		return false
	}
	mentioned := isGroup && instance.messageMentionsBot(incoming, settingsSnapshot.MentionNames)
	group := settingsSnapshot.ForGroup(conversation)
	useIntent := isGroup && !mentioned && group.IntentEnabled && policy.NewSystemOneClassifier(settingsSnapshot.SystemOne).Configured()
	probabilitySelected := false
	if isGroup && !mentioned && !useIntent {
		if !policy.SelectProbability(group.Probability) {
			return false
		}
		probabilitySelected = true
	}
	if useIntent && strings.TrimSpace(incoming.GetContent()) == "" {
		if !policy.SelectProbability(group.Probability) {
			return false
		}
		probabilitySelected = true
		useIntent = false
	}
	messageCopy, ok := proto.Clone(incoming).(*messagetype.Message)
	if !ok || messageCopy == nil {
		return false
	}
	task := messageTask{
		eventID: event.GetID(), conversation: conversation, isGroup: isGroup,
		mentioned: mentioned, useIntent: useIntent, probabilitySelected: probabilitySelected,
		message: messageCopy,
	}
	instance.mu.RLock()
	queue := instance.queue
	workerContext := instance.workerContext
	resetEpoch := instance.resetEpoch
	conversationEpoch := instance.conversationEpoch[conversation]
	if queue == nil || workerContext == nil {
		instance.mu.RUnlock()
		return false
	}
	task.resetEpoch = resetEpoch
	task.conversationEpoch = conversationEpoch
	select {
	case <-ctx.Done():
		instance.mu.RUnlock()
		return false
	case <-workerContext.Done():
		instance.mu.RUnlock()
		return false
	case queue <- task:
		instance.mu.RUnlock()
		return true
	default:
		instance.mu.RUnlock()
		slog.WarnContext(ctx, "Pig Agent 队列已满", "event_id", event.GetID(), "conversation", conversationHash(conversation))
		return false
	}
}

// isPigCommandMessage 避免管理命令进入普通 Agent 对话
func isPigCommandMessage(incoming *messagetype.Message) bool {
	if incoming == nil {
		return false
	}
	content := strings.TrimSpace(strings.ToLower(incoming.GetContent()))
	return content == "/pig" || strings.HasPrefix(content, "/pig ")
}

// Commands 暴露仅宿主管理员可调用的 PiG 命令树
func (*pigPlugin) Commands() any { return &pigCommands{} }

// runWorker 持续消费任务直至插件生命周期结束
func (instance *pigPlugin) runWorker(ctx context.Context, queue <-chan messageTask) {
	for {
		select {
		case <-ctx.Done():
			return
		case task := <-queue:
			if err := instance.handleTaskSafely(ctx, task); err != nil && !errors.Is(err, context.Canceled) {
				slog.ErrorContext(ctx, "Pig Agent 处理消息失败", "event_id", task.eventID, "conversation", conversationHash(task.conversation), "error", err)
			}
		}
	}
}

// handleTaskSafely 将单条任务的 panic 转换为可记录错误
func (instance *pigPlugin) handleTaskSafely(ctx context.Context, task messageTask) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("Agent worker panic: %v", recovered)
		}
	}()
	return instance.handleTask(ctx, task)
}

// handleTask 串行处理会话上下文、策略判断和 Agent 回复
func (instance *pigPlugin) handleTask(ctx context.Context, task messageTask) error {
	instance.resetMu.RLock()
	defer instance.resetMu.RUnlock()
	if instance.taskIsStale(task) || ctx.Err() != nil {
		return nil
	}
	lock := instance.conversationLock(task.conversation)
	lock.Lock()
	defer lock.Unlock()
	instance.mu.RLock()
	store := instance.store
	instance.mu.RUnlock()
	if store == nil {
		return errors.New("会话存储尚未就绪")
	}
	if _, err := store.WaitForEvent(ctx, task.eventID, observerWaitTimeout); err != nil {
		return fmt.Errorf("等待观察事件持久化: %w", err)
	}
	settingsSnapshot := policy.Clone(instance.Settings.Snapshot)
	group := settingsSnapshot.ForGroup(task.conversation)
	if task.isGroup && !task.mentioned {
		classifier := policy.NewSystemOneClassifier(settingsSnapshot.SystemOne)
		if group.IntentEnabled && task.useIntent && classifier.Configured() {
			shouldReply, err := classifier.ShouldReply(ctx, task.message.GetContent())
			if err == nil {
				if !shouldReply {
					return nil
				}
			} else {
				slog.WarnContext(ctx, "SystemOne 意图判断不可用，回退到群聊概率策略", "event_id", task.eventID, "error", err)
				if !policy.SelectProbability(group.Probability) {
					return nil
				}
			}
		} else if !task.probabilitySelected && !policy.SelectProbability(group.Probability) {
			return nil
		}
	}
	if strings.TrimSpace(task.message.GetContent()) == "" && len(makeMediaReferences(task.message)) == 0 && task.message.GetVoice().GetContent() == "" {
		return nil
	}
	personaID := settingsSnapshot.PersonaFor(task.conversation, task.isGroup)
	persona, err := instance.loadPersona(personaID)
	if err != nil {
		return err
	}
	session, err := instance.getAgentSession(ctx, task.conversation, task.isGroup, persona)
	if err != nil {
		return err
	}
	if err := instance.projectExternalEvents(ctx, store, session, task.conversation, task.eventID); err != nil {
		return fmt.Errorf("投影其他聊天事件: %w", err)
	}
	instance.mu.RLock()
	scope := instance.mediaScopes[task.conversation]
	instance.mu.RUnlock()
	if scope == nil {
		return errors.New("当前会话媒体工具未就绪")
	}
	scope.set(&mediaTaskContext{conversation: task.conversation, message: task.message})
	defer scope.set(nil)
	input := promptForMessage(task.message)
	before := len(session.Messages())
	agentContext, cancel := context.WithTimeout(ctx, time.Duration(settingsSnapshot.AgentTimeout)*time.Second)
	defer cancel()
	turnMessages, sendErr := session.Send(agentContext, input)
	if len(session.Messages()) > before {
		if err := store.MarkProcessed(task.conversation, task.eventID); err != nil {
			return fmt.Errorf("记录 Agent 输入事件: %w", err)
		}
	}
	if sendErr != nil {
		return fmt.Errorf("运行 PiG Session: %w", sendErr)
	}
	reply := assistantReplyText(turnMessages)
	return instance.sendAgentReply(agentContext, task.conversation, reply, replyQuote(task.message))
}

func (instance *pigPlugin) sendAgentReply(ctx context.Context, conversation, reply string, quote *messagetype.Message) error {
	if reply == "" || isNoReply(reply) {
		return nil
	}
	if instance.Messages == nil {
		return errors.New("消息发送能力未注入")
	}
	for _, part := range splitReplyMessages(reply) {
		messageType := &message.TypeText
		if quote != nil {
			messageType = &message.TypeQuote
		}
		_, err := instance.sendAgentMessage(ctx, conversation, &messagetype.Message{
			Type: messageType, Direction: messagetype.DirectionOutbound,
			Receiver: &contacttype.Contact{Username: conversation}, Quote: quote,
			Data: &messagetype.Message_Text{Text: &messagetype.Text{Content: part}},
		})
		if err != nil {
			return fmt.Errorf("发送 Agent 回复: %w", err)
		}
	}
	return nil
}

// taskIsStale 判断任务是否早于当前全局或会话记忆重置
func (instance *pigPlugin) taskIsStale(task messageTask) bool {
	instance.mu.RLock()
	defer instance.mu.RUnlock()
	return task.resetEpoch != instance.resetEpoch || task.conversationEpoch != instance.conversationEpoch[task.conversation]
}

// promptForMessage 将消息正文和附件引用组合为 PiG 用户输入
func promptForMessage(incoming *messagetype.Message) string {
	content := messageBodySummary(incoming)
	if content == "" {
		content = "请查看当前消息中的附件，并根据需要回复。"
	}
	if references := makeMediaReferences(incoming); len(references) > 0 {
		var details []string
		for _, reference := range references {
			detail := fmt.Sprintf("%s: %s", reference.ID, reference.Kind)
			if reference.origin == "引用消息" {
				detail += "（来自引用消息）"
			}
			if reference.Name != "" {
				detail += " (" + reference.Name + ")"
			}
			details = append(details, detail)
		}
		content += "\n消息附件编号：" + strings.Join(details, ", ") + "。如需查看附件，调用 read_incoming_media；不要根据占位信息或哈希猜测。"
	}
	if quote := incoming.GetQuote(); quote != nil {
		content += "\n被引用消息：" + quotedMessageSummary(quote)
	}
	return content
}

// quotedMessageSummary 为 Agent 提供安全的引用消息摘要
func quotedMessageSummary(quoted *messagetype.Message) string {
	var parts []string
	if kind := strings.TrimSpace(quoted.GetType().GetDesc()); kind != "" {
		parts = append(parts, kind)
	}
	sender := quotedSenderDisplayName(quoted)
	if sender != "" {
		parts = append(parts, "发送者 "+sender)
	}
	if quoted.GetID() != 0 {
		parts = append(parts, fmt.Sprintf("消息编号 %d", quoted.GetID()))
	}
	content := messageBodySummary(quoted)
	if content == "" {
		content = "正文未提供"
	}
	return strings.Join(parts, "，") + "：" + content
}

// quotedSenderDisplayName 返回引用原消息的可读发送者，群聊优先成员再回退会话发送者
func quotedSenderDisplayName(quoted *messagetype.Message) string {
	if quoted == nil {
		return ""
	}
	if member := quoted.GetMember(); member != nil {
		for _, name := range []string{member.GetDisplayName(), member.GetNickname(), member.GetUsername()} {
			if name != "" {
				return name
			}
		}
	}
	sender := quoted.GetSender()
	if sender.GetNickname() != "" {
		return sender.GetNickname()
	}
	return sender.GetUsername()
}

// isQuotedBot 判断引用原消息是否来自机器人，群聊优先成员再回退会话发送者
func (instance *pigPlugin) isQuotedBot(quoted *messagetype.Message, matchesBot func(string) bool) bool {
	if quoted == nil || matchesBot == nil {
		return false
	}
	if username := quoted.GetMember().GetUsername(); username != "" {
		return matchesBot(username)
	}
	return matchesBot(quoted.GetSender().GetUsername())
}

// messageBodySummary 提取常见消息类型的安全可读正文
func messageBodySummary(incoming *messagetype.Message) string {
	if incoming == nil {
		return ""
	}
	content := strings.TrimSpace(incoming.GetContent())
	if text := strings.TrimSpace(incoming.GetText().GetContent()); text != "" {
		return text
	}
	if emoji := incoming.GetEmoji(); emoji != nil {
		content = "收到一个微信表情包。"
		if description := strings.TrimSpace(emoji.GetDesc()); description != "" {
			content += "表情描述：" + description
		}
		return content
	}
	if incoming.GetImage() != nil {
		if content == "" || isImagePlaceholder(content) {
			return "收到一张图片。"
		}
		return content
	}
	if voice := incoming.GetVoice(); voice != nil {
		if transcript := strings.TrimSpace(voice.GetContent()); transcript != "" {
			return "语音识别文本：" + transcript
		}
		if content == "" {
			return "收到一条语音。"
		}
	}
	if incoming.GetVideo() != nil {
		if content == "" || isImagePlaceholder(content) {
			return "收到一段视频。"
		}
		return content
	}
	if file := incoming.GetFile(); file != nil {
		if content != "" && !isImagePlaceholder(content) {
			return content
		}
		if name := strings.TrimSpace(file.GetName()); name != "" {
			return "收到一个文件：" + name
		}
		return "收到一个文件。"
	}
	if link := incoming.GetLink(); link != nil && content == "" {
		var details []string
		if title := strings.TrimSpace(link.GetTitle()); title != "" {
			details = append(details, title)
		}
		if description := strings.TrimSpace(link.GetDesc()); description != "" {
			details = append(details, description)
		}
		if url := strings.TrimSpace(link.GetURL()); url != "" {
			details = append(details, url)
		}
		if len(details) > 0 {
			return "收到一个链接：" + strings.Join(details, "。")
		}
		return "收到一个链接。"
	}
	if card := incoming.GetNameCard(); card != nil && content == "" {
		name := strings.TrimSpace(card.GetNickname())
		if alias := strings.TrimSpace(card.GetAlias()); alias != "" {
			name += "（微信号：" + alias + "）"
		}
		if name != "" {
			return "收到一张联系人名片：" + name
		}
		return "收到一张联系人名片。"
	}
	if position := incoming.GetPosition(); position != nil && content == "" {
		if name := strings.TrimSpace(position.GetName()); name != "" {
			return "收到一个位置：" + name
		}
		if label := strings.TrimSpace(position.GetLabel()); label != "" {
			return "收到一个位置：" + label
		}
		return "收到一个位置。"
	}
	if music := incoming.GetMusic(); music != nil && content == "" {
		var details []string
		if title := strings.TrimSpace(music.GetTitle()); title != "" {
			details = append(details, title)
		}
		if artist := strings.TrimSpace(music.GetArtist()); artist != "" {
			details = append(details, artist)
		}
		if len(details) > 0 {
			return "分享了一首歌：" + strings.Join(details, " - ")
		}
		return "分享了一首歌。"
	}
	if incoming.GetAppCard() != nil && content == "" {
		return "收到一条应用卡片消息。"
	}
	if miniProgram := incoming.GetMiniProgram(); miniProgram != nil && content == "" {
		if title := strings.TrimSpace(miniProgram.GetTitle()); title != "" {
			return "收到一个小程序分享：" + title
		}
		return "收到一个小程序分享。"
	}
	if finder := incoming.GetFinder(); finder != nil && content == "" {
		if title := strings.TrimSpace(finder.GetTitle()); title != "" {
			return "收到一个视频号分享：" + title
		}
		if description := strings.TrimSpace(finder.GetDescription()); description != "" {
			return "收到一个视频号分享：" + description
		}
		return "收到一个视频号分享。"
	}
	if note := incoming.GetNote(); note != nil && content == "" {
		if title := strings.TrimSpace(note.GetTitle()); title != "" {
			return "收到一条笔记：" + title
		}
		return "收到一条笔记。"
	}
	if record := incoming.GetRecord(); record != nil && content == "" {
		if title := strings.TrimSpace(record.GetTitle()); title != "" {
			return "收到一份聊天记录：" + title
		}
		return "收到一份聊天记录。"
	}
	if incoming.GetRedPacket() != nil {
		return "收到一条红包消息。"
	}
	if incoming.GetTransfer() != nil {
		return "收到一条转账消息。"
	}
	if incoming.GetGroupCollection() != nil {
		return "收到一条群收款消息。"
	}
	if incoming.GetPat() != nil && content == "" {
		return "收到一条拍一拍消息。"
	}
	if incoming.GetSystem() != nil && content == "" {
		if incoming.GetSystem().GetRevoke() != nil {
			return "收到一条消息撤回通知。"
		}
		return "收到一条系统通知。"
	}
	if content == "" {
		if kind := strings.TrimSpace(incoming.GetType().GetDesc()); kind != "" {
			return "收到一条" + kind + "消息。"
		}
	}
	return content
}

// assistantReplyText 只提取正常结束的当前轮助手文本
func assistantReplyText(messages []agent.AgentMessage) string {
	for _, item := range slices.Backward(messages) {
		if item.Assistant == nil || item.Assistant.StopReason != ai.StopReasonStop {
			continue
		}
		var builder strings.Builder
		for _, block := range item.Assistant.Content {
			if text, ok := block.(ai.TextContent); ok {
				builder.WriteString(text.Text)
			}
		}
		return strings.TrimSpace(builder.String())
	}
	return ""
}

func isNoReply(reply string) bool {
	return strings.EqualFold(strings.TrimSpace(reply), "NO_REPLY")
}

func isImagePlaceholder(content string) bool {
	value := strings.ToLower(strings.TrimSpace(content))
	return strings.HasPrefix(value, "[") && strings.Contains(value, "x") &&
		(strings.Contains(value, "mb") || strings.Contains(value, "kb") || strings.Contains(value, "像素"))
}

// splitReplyMessages 将回复拆成最多两条紧凑消息并清除空行。
func splitReplyMessages(reply string) []string {
	lines := strings.Split(strings.ReplaceAll(reply, "\r\n", "\n"), "\n")
	parts := make([]string, 0, 2)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(parts) == 0 {
			parts = append(parts, line)
			continue
		}
		if len(parts) == 1 {
			parts = append(parts, line)
			continue
		}
		parts[1] += " " + line
	}
	return parts
}

// conversationLock 返回会话专属的串行处理锁
func (instance *pigPlugin) conversationLock(conversation string) *sync.Mutex {
	instance.conversationMu.Lock()
	defer instance.conversationMu.Unlock()
	if instance.conversationLocks == nil {
		instance.conversationLocks = make(map[string]*sync.Mutex)
	}
	lock := instance.conversationLocks[conversation]
	if lock == nil {
		lock = &sync.Mutex{}
		instance.conversationLocks[conversation] = lock
	}
	return lock
}

// messageMentionsBot 检查结构化提及、拍一拍目标及配置名称
func (instance *pigPlugin) messageMentionsBot(incoming *messagetype.Message, configuredNames []string) bool {
	if incoming == nil {
		return false
	}
	text := incoming.GetText()
	instance.mu.RLock()
	username := instance.selfUsername
	nickname := instance.selfNickname
	instance.mu.RUnlock()
	receiverUsername := incoming.GetReceiver().GetUsername()
	matchesBot := func(target string) bool {
		return target != "" && (target == username || target == receiverUsername)
	}
	if pat := incoming.GetPat(); pat != nil && matchesBot(pat.GetTo()) {
		return true
	}
	if quote := incoming.GetQuote(); quote != nil && instance.isQuotedBot(quote, matchesBot) {
		return true
	}
	if text != nil {
		for _, target := range text.GetReminds() {
			if matchesBot(target) {
				return true
			}
		}
	}
	names := append([]string(nil), configuredNames...)
	if len(names) == 0 && nickname != "" {
		names = append(names, nickname)
	}
	content := incoming.GetContent()
	if text != nil && text.GetContent() != "" {
		content = text.GetContent()
	}
	for _, name := range names {
		if policy.ContainsMention(content, name) {
			return true
		}
	}
	return false
}

// findSelf 从联系人缓存中查找机器人自身资料
func (instance *pigPlugin) findSelf(ctx context.Context) (string, string) {
	contacts, err := instance.Contacts.List(ctx)
	if err != nil {
		slog.WarnContext(ctx, "读取机器人联系人资料失败", "error", err)
		return "", ""
	}
	for _, candidate := range contacts {
		if candidate != nil && candidate.GetType() == contacttype.TypeSelf {
			return candidate.GetNickname(), candidate.GetUsername()
		}
	}
	return "", ""
}

// resolveDataDirectory 解析插件专属数据根目录
func resolveDataDirectory() (string, error) {
	if configured := os.Getenv("GOLEM_PLUGIN_DATA_DIR"); configured != "" {
		return filepath.Abs(configured)
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(filepath.Dir(executable), "data", "pig"))
}

// ensureDefaultPersona 创建默认人格，并升级仍保持旧默认内容的文件。
func ensureDefaultPersona(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if _, err := file.WriteString(defaultPersonaPrompt); err != nil {
			return errors.Join(err, file.Close())
		}
		return file.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	contentText := string(content)
	isKnownDefault := contentText == previousDefaultPersonaPrompt ||
		contentText == initialDefaultPersonaPrompt ||
		contentText == initialDefaultPersonaPrompt+"\n"
	if !isKnownDefault {
		return nil
	}
	return os.WriteFile(path, []byte(defaultPersonaPrompt), 0o600)
}

// clamp 将数值限制在配置允许的区间内
func clamp(value, minimum, maximum int) int {
	return min(max(value, minimum), maximum)
}

// Serve 初始化插件配置并启动 Golem SDK 服务
func Serve() error {
	settingsHandle, err := plugin.NewConfig(policy.Default())
	if err != nil {
		return err
	}
	return plugin.Serve(&pigPlugin{Settings: settingsHandle})
}
