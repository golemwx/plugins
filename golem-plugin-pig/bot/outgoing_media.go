package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/golemwx/sdk/business/message"
	cdntype "github.com/golemwx/sdk/types/cdn"
	contacttype "github.com/golemwx/sdk/types/contact"
	messagetype "github.com/golemwx/sdk/types/message"
)

// sendWorkspaceMedia 将 Agent 工作区内的图片、视频或文件发送到当前会话
func (instance *pigPlugin) sendWorkspaceMedia(ctx context.Context, current *mediaTaskContext, kind, path string) (uint64, error) {
	if current == nil || current.conversation == "" {
		return 0, errors.New("当前没有可发送媒体的会话")
	}
	if instance.CDN == nil {
		return 0, errors.New("CDN 上传能力未注入")
	}
	if kind != "image" && kind != "video" && kind != "file" {
		return 0, errors.New("工作区媒体仅支持图片、视频和文件；语音请转发当前消息中的语音")
	}
	path = strings.TrimSpace(path)
	if !filepath.IsLocal(path) || path == "." {
		return 0, errors.New("媒体路径必须是 Agent 工作区内的相对路径")
	}
	instance.mu.RLock()
	dataDir := instance.dataDir
	instance.mu.RUnlock()
	root, err := os.OpenRoot(filepath.Join(dataDir, "agent"))
	if err != nil {
		return 0, fmt.Errorf("打开 Agent 工作区: %w", err)
	}
	defer func() { _ = root.Close() }()

	file, err := root.Open(path)
	if err != nil {
		return 0, fmt.Errorf("打开工作区媒体: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return 0, fmt.Errorf("读取工作区媒体信息: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return 0, errors.New("媒体必须是非空普通文件")
	}
	maxBytes := int64(defaultMaxMediaBytes)
	if instance.Settings != nil && instance.Settings.Snapshot.MaxMediaBytes > 0 {
		maxBytes = instance.Settings.Snapshot.MaxMediaBytes
	}
	if info.Size() > maxBytes {
		return 0, fmt.Errorf("媒体超过 %d 字节限制", maxBytes)
	}
	contentType, err := workspaceMediaContentType(file, path, kind)
	if err != nil {
		return 0, err
	}

	uploadContext, cancel := context.WithTimeout(ctx, mediaRequestTimeout)
	defer cancel()
	receiver := &contacttype.Contact{Username: current.conversation}
	var outgoing *messagetype.Message
	switch kind {
	case "image":
		result, err := instance.CDN.UploadImage(uploadContext, &cdntype.ImageUploadMetadata{
			Purpose: cdntype.UploadPurposeChat, ContentType: contentType, Size: info.Size(),
		}, file)
		if err != nil {
			return 0, fmt.Errorf("上传图片: %w", err)
		}
		if result == nil || result.GetMedia() == nil {
			return 0, errors.New("图片上传未返回媒体信息")
		}
		outgoing = &messagetype.Message{
			Type: &message.TypeImage, Direction: messagetype.DirectionOutbound, Receiver: receiver,
			Quote: replyQuote(current.message),
			Data:  &messagetype.Message_Image{Image: &messagetype.Image{Media: result.GetMedia(), Thumb: result.GetThumb()}},
		}
	case "video":
		result, err := instance.CDN.UploadVideo(uploadContext, &cdntype.VideoUploadMetadata{
			Purpose: cdntype.UploadPurposeChat, ContentType: contentType, Size: info.Size(),
		}, file, nil)
		if err != nil {
			return 0, fmt.Errorf("上传视频: %w", err)
		}
		if result == nil || result.GetMedia() == nil {
			return 0, errors.New("视频上传未返回媒体信息")
		}
		outgoing = &messagetype.Message{
			Type: &message.TypeVideo, Direction: messagetype.DirectionOutbound, Receiver: receiver,
			Quote: replyQuote(current.message),
			Data: &messagetype.Message_Video{Video: &messagetype.Video{
				Media: result.GetMedia(), Thumb: result.GetThumb(), Duration: result.GetDuration(),
			}},
		}
	case "file":
		name := filepath.Base(path)
		result, err := instance.CDN.UploadFile(uploadContext, &cdntype.FileUploadMetadata{
			Name: name, ContentType: contentType, Size: info.Size(),
		}, file)
		if err != nil {
			return 0, fmt.Errorf("上传文件: %w", err)
		}
		if result == nil || result.GetMedia() == nil {
			return 0, errors.New("文件上传未返回媒体信息")
		}
		outgoing = &messagetype.Message{
			Type: &message.TypeFile, Direction: messagetype.DirectionOutbound, Receiver: receiver,
			Quote: replyQuote(current.message),
			Data:  &messagetype.Message_File{File: &messagetype.File{Name: &name, Media: result.GetMedia()}},
		}
	}
	receipt, err := instance.sendAgentMessage(ctx, current.conversation, outgoing)
	if err != nil {
		return 0, fmt.Errorf("发送%s: %w", kind, err)
	}
	if receipt == nil {
		return 0, nil
	}
	return receipt.GetID(), nil
}

// workspaceMediaContentType 根据内容和扩展名确定上传媒体类型
func workspaceMediaContentType(file *os.File, path, kind string) (string, error) {
	buffer := make([]byte, 512)
	count, readErr := file.Read(buffer)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return "", fmt.Errorf("读取媒体类型: %w", readErr)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("重置媒体读取位置: %w", err)
	}
	contentType, _, _ := mime.ParseMediaType(http.DetectContentType(buffer[:count]))
	if strings.HasPrefix(contentType, kind+"/") {
		return contentType, nil
	}
	extensionType, _, _ := mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(path)))
	if strings.HasPrefix(extensionType, kind+"/") {
		return extensionType, nil
	}
	if kind == "file" {
		if extensionType != "" {
			return extensionType, nil
		}
		return "application/octet-stream", nil
	}
	return "", fmt.Errorf("无法确认媒体是有效的%s文件", kind)
}
