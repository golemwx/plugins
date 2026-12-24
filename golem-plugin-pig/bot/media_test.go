package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"github.com/MichaelKinsy/PiG/ai"
	"github.com/golemwx/plugins/pig/policy"
	"github.com/golemwx/sdk/business/cdn"
	"github.com/golemwx/sdk/plugin"
	cdntype "github.com/golemwx/sdk/types/cdn"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
)

// imageDownloadRecorder 记录图片 CDN 请求
type imageDownloadRecorder struct {
	cdn.Ability                           // 其余能力不参与测试
	metadata    *cdntype.DownloadMetadata // 插件提交的下载参数
	cover       *cdntype.DownloadMetadata // 插件提交的视频封面参数
	data        []byte                    // CDN 返回的图片内容
}

// DownloadImage 记录元数据并返回测试图片
func (recorder *imageDownloadRecorder) DownloadImage(_ context.Context, metadata *cdntype.DownloadMetadata) (io.ReadCloser, error) {
	recorder.metadata = metadata
	return io.NopCloser(bytes.NewReader(recorder.data)), nil
}

// DownloadVideoCover 记录视频封面请求并返回测试图片
func (recorder *imageDownloadRecorder) DownloadVideoCover(_ context.Context, metadata *cdntype.DownloadMetadata) (io.ReadCloser, error) {
	recorder.cover = metadata
	return io.NopCloser(bytes.NewReader(recorder.data)), nil
}

// TestReadIncomingImagePassesIDAndKeyToCDN 验证仅凭 ID 和 AES key 即可交付视觉内容
func TestReadIncomingImagePassesIDAndKeyToCDN(t *testing.T) {
	imageData := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0, 0, 0}
	recorder := &imageDownloadRecorder{data: imageData}
	instance := &pigPlugin{CDN: recorder, Settings: &plugin.Config[policy.Config]{Snapshot: policy.Default()}}
	current := &mediaTaskContext{message: &messagetype.Message{
		Data: &messagetype.Message_Image{Image: &messagetype.Image{
			Media: &messagetype.Media{FileID: "cdnmidimgurl-value", AesKey: "key"},
		}},
	}}
	result, err := instance.readIncomingMedia(t.Context(), current, "1")
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("读取图片失败：%v, %v", result, err)
	}
	if media := recorder.metadata.GetMedia(); media.GetFileID() != "cdnmidimgurl-value" || media.GetAesKey() != "key" || media.GetSize() != 0 {
		t.Fatalf("CDN 元数据不符：%v", media)
	}
	image, ok := result.Content[1].(ai.ImageContent)
	if !ok || image.Data != base64.StdEncoding.EncodeToString(imageData) || image.MimeType != "image/jpeg" {
		t.Fatalf("图片内容不符：%v", result.Content[1])
	}
}

// TestReadQuotedImageUsesQuoteMedia 验证引用图片通过当前轮媒体编号读取
func TestReadQuotedImageUsesQuoteMedia(t *testing.T) {
	imageData := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0, 0, 0}
	recorder := &imageDownloadRecorder{data: imageData}
	instance := &pigPlugin{CDN: recorder, Settings: &plugin.Config[policy.Config]{Snapshot: policy.Default()}}
	current := &mediaTaskContext{message: &messagetype.Message{
		Quote: &messagetype.Message{ID: 82, Data: &messagetype.Message_Image{Image: &messagetype.Image{
			Media: &messagetype.Media{FileID: "quoted-image", AesKey: "quoted-key"},
		}}},
	}}

	references := makeMediaReferences(current.message)
	if len(references) != 1 || references[0].ID != "1" || references[0].origin != "引用消息" {
		t.Fatalf("引用媒体引用表 = %+v", references)
	}
	result, err := instance.readIncomingMedia(t.Context(), current, "1")
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("读取引用图片失败：%v, %v", result, err)
	}
	label, ok := result.Content[0].(ai.TextContent)
	if !ok || !strings.Contains(label.Text, "引用消息图片") || recorder.metadata.GetMedia().GetFileID() != "quoted-image" {
		t.Fatalf("引用图片来源或 CDN 参数不符：%v, %v", result.Content[0], recorder.metadata)
	}
}

// TestReadMD5OnlyQuotedEmojiExplainsUnavailablePreview 验证仅有 MD5 的引用表情不会伪报 CDN 元数据错误
func TestReadMD5OnlyQuotedEmojiExplainsUnavailablePreview(t *testing.T) {
	current := &mediaTaskContext{message: &messagetype.Message{
		Quote: &messagetype.Message{Data: &messagetype.Message_Emoji{Emoji: &messagetype.Emoji{
			Media: &messagetype.Media{MD5: "29188ac4b23fc60254c924e1dd858831"},
		}}},
	}}
	instance := &pigPlugin{}
	result, err := instance.readIncomingMedia(t.Context(), current, "1")
	if err != nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("仅 MD5 表情读取结果 = %v, %v", result, err)
	}
	message, ok := result.Content[0].(ai.TextContent)
	if !ok || !strings.Contains(message.Text, "只包含微信 MD5") || !strings.Contains(message.Text, "不能据此判断表情内容") {
		t.Fatalf("缺少无预览说明：%v", result.Content[0])
	}
}

// TestReadIncomingVideoCoverReturnsImage 验证视频工具只交付 CDN 视频封面
func TestReadIncomingVideoCoverReturnsImage(t *testing.T) {
	coverData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	recorder := &imageDownloadRecorder{data: coverData}
	instance := &pigPlugin{CDN: recorder, Settings: &plugin.Config[policy.Config]{Snapshot: policy.Default()}}
	current := &mediaTaskContext{message: &messagetype.Message{Data: &messagetype.Message_Video{Video: &messagetype.Video{
		Media: &messagetype.Media{FileID: "video-id", AesKey: "video-key", Size: 12},
		Thumb: &messagetype.Media{FileID: "cover-id", AesKey: "cover-key", Size: 8},
	}}}}
	result, err := instance.readIncomingMedia(t.Context(), current, "1")
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("读取视频封面失败：%v, %v", result, err)
	}
	image, ok := result.Content[1].(ai.ImageContent)
	if !ok || image.MimeType != "image/png" || recorder.cover.GetMedia().GetFileID() != "cover-id" {
		t.Fatalf("视频封面结果不符：%v", result.Content)
	}
}

// TestForwardQuotedVoicePreservesSource 验证引用语音转发保留原始语音载荷
func TestForwardQuotedVoicePreservesSource(t *testing.T) {
	format := int32(4)
	sender := &replyMessageRecorder{}
	instance := &pigPlugin{Messages: sender}
	quote := fullQuoteFixture()
	quote.Data = &messagetype.Message_Voice{Voice: &messagetype.Voice{
		Media:    &messagetype.Media{FileID: "voice-id", AesKey: "voice-key", Size: 128},
		Duration: 2300, Format: &format,
	}}
	current := &mediaTaskContext{conversation: "room@chatroom", message: &messagetype.Message{Quote: quote}}
	if _, err := instance.forwardIncomingMedia(t.Context(), current, "1"); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("发送语音次数 = %d", len(sender.sent))
	}
	outgoing := sender.sent[0]
	if outgoing.GetDirection() != messagetype.DirectionOutbound || outgoing.GetReceiver().GetUsername() != "room@chatroom" ||
		outgoing.GetID() != 82 || outgoing.GetVoice().GetMedia().GetFileID() != "voice-id" ||
		outgoing.GetVoice().GetDuration() != 2300 || outgoing.GetVoice().GetFormat() != 4 ||
		outgoing.GetQuote() == nil || outgoing.GetQuote() == quote || !proto.Equal(outgoing.GetQuote(), quote) {
		t.Fatalf("转发语音载荷不符：%v", outgoing)
	}
}

// TestPigAgentToolsIncludeReminderAndEmojiActions 验证会话能使用自定义工具
func TestPigAgentToolsIncludeReminderAndEmojiActions(t *testing.T) {
	instance := &pigPlugin{}
	found := map[string]bool{}
	for _, tool := range instance.agentTools(&mediaScope{}, "alice", false) {
		found[tool.Name()] = true
	}
	for _, name := range []string{
		"create_reminder", "list_reminders", "cancel_reminder", "save_incoming_emoji", "search_saved_emojis",
		"send_saved_emoji", "forward_incoming_media", "send_workspace_media", "revoke_agent_message",
	} {
		if !found[name] {
			t.Errorf("agentTools() missing %q", name)
		}
	}
}
