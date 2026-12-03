package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	emojilib "github.com/golemwx/plugins/pig/emoji"
	"github.com/golemwx/sdk/business/message"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
)

// incomingEmojiMD5 只接受微信表情载荷中的有效原生标识
func incomingEmojiMD5(sticker *messagetype.Emoji) string {
	if id := emojilib.NormalizeMD5(sticker.GetMedia().GetMD5()); id != "" {
		return id
	}
	return emojilib.NormalizeMD5(sticker.GetExternMD5())
}

// canCollectEmoji 按真实入站会话及宿主绑定账号判断能否收藏
func (instance *pigPlugin) canCollectEmoji(ctx context.Context, current *mediaTaskContext, reference mediaReference) bool {
	incoming := current.message
	if incoming.GetDirection() != messagetype.DirectionInbound || reference.Kind != "emoji" ||
		incomingEmojiMD5(reference.message.GetEmoji()) == "" || instance.Settings == nil {
		return false
	}
	conversation, group := conversationFor(incoming)
	if conversation == "" || conversation != current.conversation {
		return false
	}
	group = group || incoming.GetMember() != nil
	switch instance.Settings.Snapshot.CollectionScope() {
	case "all":
		return true
	case "private":
		return !group
	case "owner_private":
		if group || instance.Contacts == nil {
			return false
		}
		owner, err := instance.Contacts.GetOwner(ctx)
		return err == nil && owner.GetUsername() == conversation
	default:
		return false
	}
}

// shouldSuggestEmojiCollection 避免为不允许、已收录或超额的表情请求模型分析
func (instance *pigPlugin) shouldSuggestEmojiCollection(ctx context.Context, current *mediaTaskContext, reference mediaReference) bool {
	if !instance.canCollectEmoji(ctx, current, reference) {
		return false
	}
	instance.mu.RLock()
	library := instance.emojis
	instance.mu.RUnlock()
	if library == nil {
		return false
	}
	allowed, err := library.CanAdd(ctx, incomingEmojiMD5(reference.message.GetEmoji()))
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "查询表情收藏额度失败", "error", err)
	}
	return err == nil && allowed
}

// saveIncomingEmoji 只收藏本轮已读图的表情，不为入库重新下载
func (instance *pigPlugin) saveIncomingEmoji(ctx context.Context, current *mediaTaskContext, mediaID, emotion, meaning, usage string) (emojilib.Entry, error) {
	reference, ok := findMediaReference(current.message, mediaID)
	if !ok || reference.Kind != "emoji" {
		return emojilib.Entry{}, errors.New("media_id 不是当前消息或引用消息中的表情包")
	}
	if _, viewed := current.viewedEmojis[reference.ID]; !viewed {
		return emojilib.Entry{}, errors.New("只能收藏本轮已通过 read_incoming_media 查看过的表情")
	}
	if !instance.canCollectEmoji(ctx, current, reference) {
		return emojilib.Entry{}, errors.New("当前表情不在收藏范围内，或缺少微信原生 MD5")
	}
	instance.mu.RLock()
	library := instance.emojis
	instance.mu.RUnlock()
	if library == nil {
		return emojilib.Entry{}, errors.New("表情库尚未就绪")
	}
	sticker := reference.message.GetEmoji()
	return library.Save(ctx, incomingEmojiMD5(sticker), sticker.GetDesc(), emotion, meaning, usage)
}

// searchSavedEmojis 将库内匹配结果格式化为模型可用的编号和说明
func (instance *pigPlugin) searchSavedEmojis(ctx context.Context, query string) (string, error) {
	instance.mu.RLock()
	library := instance.emojis
	instance.mu.RUnlock()
	if library == nil {
		return "", errors.New("表情库尚未就绪")
	}
	entries, err := library.Search(ctx, query)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "没有找到合适的已保存表情。", nil
	}
	var builder strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&builder, "编号：%s；情绪：%s；含义：%s；适用场景：%s", entry.ID, entry.Emotion, entry.Meaning, entry.Usage)
		if entry.Desc != "" {
			fmt.Fprintf(&builder, "；原描述：%s", entry.Desc)
		}
		builder.WriteByte('\n')
	}
	return strings.TrimSpace(builder.String()), nil
}

// sendSavedEmoji 通过微信原生 MD5 向当前会话发送已收藏的表情
func (instance *pigPlugin) sendSavedEmoji(ctx context.Context, conversation, id string, quote *messagetype.Message) (uint64, error) {
	instance.mu.RLock()
	library := instance.emojis
	instance.mu.RUnlock()
	if library == nil {
		return 0, errors.New("表情库尚未就绪")
	}
	entry, err := library.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	return instance.sendWechatEmoji(ctx, conversation, entry.ID, quote)
}

// sendWechatEmoji 复用微信已有表情，不上传图片或传递 CDN 凭据
func (instance *pigPlugin) sendWechatEmoji(ctx context.Context, conversation, md5 string, quote *messagetype.Message) (uint64, error) {
	if md5 == "" {
		return 0, errors.New("表情缺少可发送的微信 MD5")
	}
	if instance.Messages == nil {
		return 0, errors.New("消息发送能力未注入")
	}
	receiver := &contacttype.Contact{Username: conversation}
	outgoing := &messagetype.Message{
		Type: &message.TypeEmoji, Direction: messagetype.DirectionOutbound, Receiver: receiver, Quote: quote,
		Data: &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{
			ExternMD5: md5, Media: &messagetype.Media{MD5: md5},
		}},
	}
	receipt, err := instance.sendAgentMessage(ctx, conversation, outgoing)
	if err != nil {
		return 0, fmt.Errorf("发送微信表情: %w", err)
	}
	if receipt == nil {
		return 0, nil
	}
	return receipt.GetID(), nil
}
