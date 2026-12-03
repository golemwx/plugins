package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	reminderdata "github.com/golemwx/plugins/pig/reminders"
	"github.com/golemwx/sdk/business/message"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
)

const (
	reminderPollInterval = time.Second
	reminderSendTimeout  = 30 * time.Second
)

// reminderTarget 返回创建提醒的发起人标识。
func reminderTarget(incoming *messagetype.Message) string {
	if incoming == nil {
		return ""
	}
	_, isGroup := conversationFor(incoming)
	if isGroup {
		return incoming.GetMember().GetUsername()
	}
	return incoming.GetSender().GetUsername()
}

// reminderMentionName 解析群内提及使用的显示名称。
func reminderMentionName(incoming *messagetype.Message) string {
	if member := incoming.GetMember(); member != nil {
		for _, name := range []string{member.GetDisplayName(), member.GetNickname(), member.GetRemark(), member.GetUsername()} {
			if name = strings.TrimSpace(name); name != "" {
				return name
			}
		}
	}
	return ""
}

func formatReminderList(items []reminderdata.Reminder) string {
	if len(items) == 0 {
		return "没有待办提醒。"
	}
	var builder strings.Builder
	for _, item := range items {
		fmt.Fprintf(&builder, "编号 %s；%s；%s", item.ID, item.DueAt.Local().Format("2006-01-02 15:04:05"), item.Content)
		if item.Failed {
			builder.WriteString("（发送失败）")
		}
		builder.WriteByte('\n')
	}
	return strings.TrimSpace(builder.String())
}

func (instance *pigPlugin) startReminderRunner(ctx context.Context) error {
	instance.reminderMu.Lock()
	defer instance.reminderMu.Unlock()
	if instance.reminderCancel != nil {
		return errors.New("PiG 提醒调度器已启动")
	}
	if instance.reminders == nil {
		return errors.New("PiG 提醒存储尚未就绪")
	}
	runnerContext, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	instance.reminderCancel = cancel
	instance.reminderDone = done
	go func() {
		defer close(done)
		instance.runReminderRunner(runnerContext)
	}()
	return nil
}

func (instance *pigPlugin) stopReminderRunner(ctx context.Context) error {
	instance.reminderMu.Lock()
	cancel, done := instance.reminderCancel, instance.reminderDone
	instance.reminderMu.Unlock()
	if cancel == nil || done == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		instance.reminderMu.Lock()
		if instance.reminderDone == done {
			instance.reminderCancel = nil
			instance.reminderDone = nil
		}
		instance.reminderMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (instance *pigPlugin) runReminderRunner(ctx context.Context) {
	ticker := time.NewTicker(reminderPollInterval)
	defer ticker.Stop()
	instance.deliverDueReminders(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			instance.deliverDueReminders(ctx)
		}
	}
}

func (instance *pigPlugin) deliverDueReminders(ctx context.Context) {
	instance.deliverDueRemindersAt(ctx, time.Now())
}

func (instance *pigPlugin) deliverDueRemindersAt(ctx context.Context, now time.Time) {
	instance.mu.RLock()
	store := instance.reminders
	instance.mu.RUnlock()
	if store == nil {
		return
	}
	for _, item := range store.Due(now) {
		if ctx.Err() != nil {
			return
		}
		sendContext, cancel := context.WithTimeout(ctx, reminderSendTimeout)
		err := instance.sendReminder(sendContext, item)
		cancel()
		if err != nil {
			if retryErr := store.Retry(item.ID, time.Now()); retryErr != nil {
				slog.ErrorContext(ctx, "持久化提醒重试状态失败", "reminder_id", item.ID, "error", retryErr)
			}
			slog.ErrorContext(ctx, "发送 PiG 定时提醒失败", "reminder_id", item.ID, "error", err)
			continue
		}
		if err := store.Complete(item.ID); err != nil {
			slog.ErrorContext(ctx, "清理已发送提醒失败", "reminder_id", item.ID, "error", err)
		}
	}
}

func (instance *pigPlugin) sendReminder(ctx context.Context, item reminderdata.Reminder) error {
	if instance.Messages == nil {
		return errors.New("消息发送能力未注入")
	}
	content := item.Content
	var reminds []string
	if item.IsGroup {
		content = "@" + item.MentionName + " " + content
		reminds = []string{item.Target}
	}
	receiver := item.Conversation
	if receiver == "" {
		return errors.New("提醒缺少原始会话信息，拒绝向私聊发送")
	}
	receipt, err := instance.Messages.Send(ctx, &messagetype.Message{
		Type: &message.TypeText, Direction: messagetype.DirectionOutbound,
		Receiver: &contacttype.Contact{Username: receiver},
		Data:     &messagetype.Message_Text{Text: &messagetype.Text{Content: content, Reminds: reminds}},
	})
	if err != nil {
		return err
	}
	if receipt != nil && receipt.GetID() != 0 {
		instance.mu.RLock()
		store := instance.store
		instance.mu.RUnlock()
		if store != nil {
			if err := store.MarkAgentMessage(receiver, receipt.GetID()); err != nil {
				slog.ErrorContext(ctx, "关联提醒出站消息失败", "reminder_id", item.ID, "error", err)
			}
		}
	}
	return nil
}

func (instance *pigPlugin) createReminder(incoming *messagetype.Message, delaySeconds int64, content string) (reminderdata.Reminder, error) {
	target := reminderTarget(incoming)
	if target == "" {
		return reminderdata.Reminder{}, errors.New("无法识别提醒接收人")
	}
	conversationID, isGroup := conversationFor(incoming)
	if conversationID == "" {
		return reminderdata.Reminder{}, errors.New("无法识别提醒所在会话")
	}
	mentionName := ""
	if isGroup {
		mentionName = reminderMentionName(incoming)
		if mentionName == "" {
			return reminderdata.Reminder{}, errors.New("无法识别群内提醒对象")
		}
	}
	if delaySeconds < 1 || delaySeconds > int64(reminderdata.MaxDuration/time.Second) {
		return reminderdata.Reminder{}, errors.New("提醒时间必须在 1 秒到一年以内")
	}
	instance.mu.RLock()
	store := instance.reminders
	instance.mu.RUnlock()
	if store == nil {
		return reminderdata.Reminder{}, errors.New("提醒存储尚未就绪")
	}
	return store.AddForConversation(target, conversationID, mentionName, isGroup, content, time.Now().Add(time.Duration(delaySeconds)*time.Second))
}

func (instance *pigPlugin) listReminders(incoming *messagetype.Message) string {
	target := reminderTarget(incoming)
	if target == "" {
		return "无法识别当前发起人。"
	}
	instance.mu.RLock()
	store := instance.reminders
	instance.mu.RUnlock()
	if store == nil {
		return "提醒存储尚未就绪。"
	}
	return formatReminderList(store.List(target))
}

func (instance *pigPlugin) cancelReminder(incoming *messagetype.Message, id string) (bool, error) {
	target := reminderTarget(incoming)
	if target == "" {
		return false, nil
	}
	instance.mu.RLock()
	store := instance.reminders
	instance.mu.RUnlock()
	if store == nil {
		return false, errors.New("提醒存储尚未就绪")
	}
	return store.Cancel(id, target)
}
