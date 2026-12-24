package bot

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/golemwx/plugins/pig/policy"
	"github.com/golemwx/sdk/business/cdn"
	"github.com/golemwx/sdk/plugin"
	cdntype "github.com/golemwx/sdk/types/cdn"
	messagetype "github.com/golemwx/sdk/types/message"
	"google.golang.org/protobuf/proto"
)

// workspaceUploadRecorder 记录 Agent 工作区媒体上传请求
type workspaceUploadRecorder struct {
	cdn.Ability                                // 未模拟的 CDN 能力
	imageMetadata *cdntype.ImageUploadMetadata // 图片上传参数
	videoMetadata *cdntype.VideoUploadMetadata // 视频上传参数
	fileMetadata  *cdntype.FileUploadMetadata  // 文件上传参数
	imageData     []byte                       // 上传的图片内容
	videoData     []byte                       // 上传的视频内容
	fileData      []byte                       // 上传的文件内容
}

// UploadImage 记录图片上传元数据和内容
func (recorder *workspaceUploadRecorder) UploadImage(_ context.Context, metadata *cdntype.ImageUploadMetadata, source io.Reader) (*cdntype.ImageUploadResult, error) {
	recorder.imageMetadata = metadata
	data, err := io.ReadAll(source)
	recorder.imageData = data
	return &cdntype.ImageUploadResult{Media: &messagetype.Media{FileID: "uploaded-image"}}, err
}

// UploadVideo 记录视频上传元数据和内容
func (recorder *workspaceUploadRecorder) UploadVideo(_ context.Context, metadata *cdntype.VideoUploadMetadata, source, _ io.Reader) (*cdntype.VideoUploadResult, error) {
	recorder.videoMetadata = metadata
	data, err := io.ReadAll(source)
	recorder.videoData = data
	return &cdntype.VideoUploadResult{Media: &messagetype.Media{FileID: "uploaded-video"}, Duration: 4.5}, err
}

// UploadFile 记录文件上传元数据和内容
func (recorder *workspaceUploadRecorder) UploadFile(_ context.Context, metadata *cdntype.FileUploadMetadata, source io.Reader) (*cdntype.FileUploadResult, error) {
	recorder.fileMetadata = metadata
	data, err := io.ReadAll(source)
	recorder.fileData = data
	return &cdntype.FileUploadResult{Media: &messagetype.Media{FileID: "uploaded-file"}}, err
}

// TestSendWorkspaceMediaUploadsCommonTypes 验证工作区媒体上传后发送到当前会话并携带引用
func TestSendWorkspaceMediaUploadsCommonTypes(t *testing.T) {
	tests := []struct {
		name string
		kind string
		path string
		data []byte
	}{
		{name: "image", kind: "image", path: "image.png", data: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}},
		{name: "video", kind: "video", path: "clip.mp4", data: []byte("video data")},
		{name: "file", kind: "file", path: "notes.txt", data: []byte("hello")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "agent")
			path := filepath.Join(workspace, test.path)
			if err := os.MkdirAll(workspace, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, test.data, 0o600); err != nil {
				t.Fatal(err)
			}
			uploader := &workspaceUploadRecorder{}
			sender := &replyMessageRecorder{receiptID: 99}
			instance := &pigPlugin{
				dataDir: root, CDN: uploader, Messages: sender,
				Settings: &plugin.Config[policy.Config]{Snapshot: policy.Config{MaxMediaBytes: 1024}},
			}
			quote := fullQuoteFixture()
			current := &mediaTaskContext{conversation: "alice", message: &messagetype.Message{Quote: quote}}
			messageID, err := instance.sendWorkspaceMedia(t.Context(), current, test.kind, test.path)
			if err != nil || messageID != 99 {
				t.Fatalf("sendWorkspaceMedia() = (%d, %v)", messageID, err)
			}
			if len(sender.sent) != 1 || sender.sent[0].GetReceiver().GetUsername() != "alice" ||
				sender.sent[0].GetQuote() == nil || sender.sent[0].GetQuote() == quote ||
				!proto.Equal(sender.sent[0].GetQuote(), quote) {
				t.Fatalf("出站消息目标或引用不符：%v", sender.sent)
			}
			switch test.kind {
			case "image":
				if !bytes.Equal(uploader.imageData, test.data) || uploader.imageMetadata.GetContentType() != "image/png" || sender.sent[0].GetImage().GetMedia().GetFileID() != "uploaded-image" {
					t.Fatalf("图片上传或消息载荷不符：%v", sender.sent[0])
				}
			case "video":
				if !bytes.Equal(uploader.videoData, test.data) || uploader.videoMetadata.GetContentType() != "video/mp4" || sender.sent[0].GetVideo().GetDuration() != 4.5 {
					t.Fatalf("视频上传或消息载荷不符：%v", sender.sent[0])
				}
			case "file":
				if !bytes.Equal(uploader.fileData, test.data) || uploader.fileMetadata.GetName() != "notes.txt" || sender.sent[0].GetFile().GetMedia().GetFileID() != "uploaded-file" {
					t.Fatalf("文件上传或消息载荷不符：%v", sender.sent[0])
				}
			}
		})
	}
}

// TestSendWorkspaceMediaRejectsOutsideFiles 验证工作区外文件及新语音不会被发送
func TestSendWorkspaceMediaRejectsOutsideFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	uploader := &workspaceUploadRecorder{}
	sender := &replyMessageRecorder{}
	instance := &pigPlugin{dataDir: root, CDN: uploader, Messages: sender}
	current := &mediaTaskContext{conversation: "alice"}
	if _, err := instance.sendWorkspaceMedia(t.Context(), current, "image", "../secret.png"); err == nil {
		t.Fatal("工作区外路径应被拒绝")
	}
	if _, err := instance.sendWorkspaceMedia(t.Context(), current, "voice", "voice.mp3"); err == nil {
		t.Fatal("当前 SDK 不支持的本地语音上传应被拒绝")
	}
	if uploader.imageMetadata != nil || uploader.videoMetadata != nil || uploader.fileMetadata != nil || len(sender.sent) != 0 {
		t.Fatal("拒绝的媒体仍触发上传或发送")
	}
}
