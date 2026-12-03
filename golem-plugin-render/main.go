package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/golemwx/sdk/plugin"
	capabilitytype "github.com/golemwx/sdk/types/capability"
	plugintype "github.com/golemwx/sdk/types/plugin"
	"github.com/macawls/ogre/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// pluginID 同时用于 Frame 插件身份和数据目录名
	pluginID = "render"
	// textCapabilityName 是公开的文本转图片能力名
	textCapabilityName = "render.image.text"
	// markdownCapabilityName 是公开的 Markdown 转图片能力名
	markdownCapabilityName = "render.image.markdown"
	// htmlCapabilityName 是公开的 HTML 转图片能力名
	htmlCapabilityName = "render.image.html"
	// jsonContentType 是请求 JSON 载荷的内容类型
	jsonContentType = "application/json"
	// pngContentType 是渲染图片的内容类型
	pngContentType = "image/png"
)

// renderPlugin 提供按能力名调用的图片渲染服务
type renderPlugin struct {
	fonts            *fontLibrary       // 按需加载并缓存字体
	fontDirectory    string             // 可选字体覆盖目录
	htmlRenderer     *ogre.Renderer     // 缓存字体的 Ogre 引擎
	htmlRendererErr  error              // Ogre 初始化失败时缓存错误
	htmlRendererOnce sync.Once          // 惰性初始化 Ogre
	htmlRenderSlots  chan struct{}      // Ogre 复用可变字体面，同时只渲染一个请求
	htmlSlotsOnce    sync.Once          // 惰性创建渲染槽位
	imageFetcher     remoteImageFetcher // 可替换的远程图片下载器
}

// Metadata 声明图片插件元数据
func (*renderPlugin) Metadata() *plugintype.Metadata {
	return &plugintype.Metadata{
		ID:          pluginID,
		Name:        "图片渲染",
		Description: "将纯文本、Markdown 和 HTML 渲染为 PNG 图片",
		Priority:    100,
	}
}

// Capabilities 声明文本、Markdown 和 HTML 转 PNG 图片能力
func (*renderPlugin) Capabilities() []*capabilitytype.Spec {
	return []*capabilitytype.Spec{
		{Name: textCapabilityName, Description: "接收 application/json 纯文本，返回 image/png"},
		{Name: markdownCapabilityName, Description: "接收 application/json Markdown，返回 image/png"},
		{Name: htmlCapabilityName, Description: "接收 application/json HTML，返回 image/png"},
	}
}

// OnCapability 校验请求并返回渲染图片
func (instance *renderPlugin) OnCapability(
	ctx context.Context,
	request *capabilitytype.Request,
) (*capabilitytype.Result, error) {
	name := request.GetName()
	if name != textCapabilityName && name != markdownCapabilityName && name != htmlCapabilityName {
		return nil, status.Error(codes.NotFound, "未知图片渲染能力")
	}
	if request.GetFormat() != jsonContentType {
		return nil, status.Error(codes.InvalidArgument, "仅支持 application/json 请求")
	}

	if name == htmlCapabilityName {
		input, err := decodeHTMLRequest(request.GetPayload())
		if err != nil {
			return nil, err
		}
		output, err := instance.renderHTML(ctx, input)
		if err != nil {
			return nil, err
		}
		return &capabilitytype.Result{Format: pngContentType, Payload: output}, nil
	}

	markdown := name == markdownCapabilityName
	input, err := decodeRequest(request.GetPayload(), markdown)
	if err != nil {
		return nil, err
	}
	output, err := renderImage(ctx, instance.fonts, input, markdown)
	if err != nil {
		return nil, err
	}
	return &capabilitytype.Result{Format: pngContentType, Payload: output}, nil
}

// main 启动图片渲染插件并报告启动错误
func main() {
	executable, err := os.Executable()
	if err != nil {
		slog.Error("无法定位渲染插件的数据目录", "error", err)
		os.Exit(1)
	}
	directory := fontDirectory(executable)
	instance := &renderPlugin{fonts: newFontLibrary(directory), fontDirectory: directory}
	if err := plugin.Serve(instance); err != nil {
		slog.Error("图片渲染插件启动失败", "error", err)
		os.Exit(1)
	}
}

// fontDirectory 将字体目录固定在插件二进制所在目录下，不依赖工作目录
func fontDirectory(executable string) string {
	return filepath.Join(filepath.Dir(executable), "data", pluginID)
}
