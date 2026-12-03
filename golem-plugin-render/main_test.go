package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	capabilitytype "github.com/golemwx/sdk/types/capability"
	"golang.org/x/image/font/gofont/goregular"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestDescriptor 核对发现时使用的插件 ID 和公开能力名
func TestDescriptor(t *testing.T) {
	instance := &renderPlugin{}
	specs := instance.Capabilities()
	if instance.Metadata().GetID() != "render" || len(specs) != 3 ||
		specs[0].GetName() != "render.image.text" || specs[1].GetName() != "render.image.markdown" ||
		specs[2].GetName() != "render.image.html" {
		t.Fatalf("插件声明不符: %v %v", instance.Metadata(), specs)
	}
	bin := filepath.Join(t.TempDir(), "plugins", "golem-plugin-render.exe")
	if got := fontDirectory(bin); got != filepath.Join(filepath.Dir(bin), "data", "render") {
		t.Fatalf("字体目录错误: %s", got)
	}
}

// TestContract 验证错误、旧能力名以及两个接口之间的字段隔离
func TestContract(t *testing.T) {
	instance := &renderPlugin{}
	cases := []struct {
		name    string     // 能力名
		format  string     // 请求格式
		payload string     // JSON 原文
		code    codes.Code // 预期状态
	}{
		{"image.text", jsonContentType, `{"text":"hello"}`, codes.NotFound},
		{"image.html", jsonContentType, `{"html":"<h1>hello</h1>"}`, codes.NotFound},
		{textCapabilityName, "text/plain", "hi", codes.InvalidArgument},
		{markdownCapabilityName, "text/markdown", "# hi", codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi","unknown":true}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi"}{}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi","font_size":73}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi","width":239}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi","font_color":"#fff"}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"text":"hi","bg_color":"red"}`, codes.InvalidArgument},
		{textCapabilityName, jsonContentType, `{"markdown":"# heading"}`, codes.InvalidArgument},
		{markdownCapabilityName, jsonContentType, `{"text":"hi"}`, codes.InvalidArgument},
		{markdownCapabilityName, jsonContentType, `{"markdown":" "}`, codes.InvalidArgument},
		{markdownCapabilityName, jsonContentType, `{"text":"","markdown":"hi"}`, codes.InvalidArgument},
	}
	for _, trial := range cases {
		_, err := instance.OnCapability(t.Context(), &capabilitytype.Request{
			Name: trial.name, Format: trial.format, Payload: []byte(trial.payload),
		})
		if status.Code(err) != trial.code {
			t.Errorf("%s %s: 错误 %v，预期 %v", trial.name, trial.payload, err, trial.code)
		}
	}
	request, err := decodeRequest([]byte(`{"text":"你好"}`), false)
	if err != nil || request.FontSize != 30 || request.Width != 1000 || request.FontColor != "#202124" || request.BGColor != "#FFFFFF" {
		t.Fatalf("默认值错误: %+v %v", request, err)
	}
}

// invokePNG 通过公开能力接口获取 PNG 字节
func invokePNG(t *testing.T, instance *renderPlugin, name, content string) []byte {
	t.Helper()
	field := "text"
	if name == markdownCapabilityName {
		field = "markdown"
	}
	payload, err := json.Marshal(map[string]any{field: content, "width": 640, "font_size": 32})
	if err != nil {
		t.Fatal(err)
	}
	result, err := instance.OnCapability(t.Context(), &capabilitytype.Request{Name: name, Format: jsonContentType, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if result.GetFormat() != "image/png" {
		t.Fatalf("输出类型: %q", result.GetFormat())
	}
	return result.GetPayload()
}

// checkColorPNG 解码图片并区分黑白文字和真正的彩色 emoji 像素
func checkColorPNG(t *testing.T, data []byte, expectedWidth int) image.Rectangle {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	var dark, colorful int
	for pixelY := range bounds.Dy() {
		for pixelX := range bounds.Dx() {
			red, green, blue, _ := img.At(pixelX, pixelY).RGBA()
			if max(red, green, blue) < 0x4000 {
				dark++
			}
			if max(red, green, blue)-min(red, green, blue) > 0x4000 {
				colorful++
			}
		}
	}
	if expectedWidth > 0 && bounds.Dx() != expectedWidth || dark < 32 || colorful < 32 {
		t.Fatalf("字形或颜色缺失: %s, 深色像素 %d, 彩色像素 %d", bounds, dark, colorful)
	}
	return bounds
}

// TestEmbeddedRendering 不使用系统字体，验证纯文本和 Markdown 都能渲染 CJK 与彩色 emoji
func TestEmbeddedRendering(t *testing.T) {
	instance := &renderPlugin{fonts: newFontLibrary(t.TempDir())}
	textBounds := checkColorPNG(t, invokePNG(t, instance, textCapabilityName, "你好，世界！\n日本語・한국어 👋🌸🎉"), 640)
	markdown := "# 你好，世界！ 👋\n\n**日本語** 和 *한국어*，`code` 与 ~~旧文字~~。\n\n" +
		"- [x] 渲染 🌸\n- 第二项\n\n> 引用\n\n```go\nreturn true\n```\n\n" +
		"| 语言 | 状态 |\n| :--- | ---: |\n| 中文 | 🎉 |"
	markdownBounds := checkColorPNG(t, invokePNG(t, instance, markdownCapabilityName, markdown), 640)
	if markdownBounds.Dy() <= textBounds.Dy() {
		t.Fatalf("Markdown 块未展开: %s / %s", markdownBounds, textBounds)
	}
}

// TestAutoWidth 验证自动宽度会收窄文本、代码块和表格，并保留显式固定宽度
func TestAutoWidth(t *testing.T) {
	instance := &renderPlugin{fonts: newFontLibrary(t.TempDir())}
	for _, trial := range []struct {
		name     string // 测试场景
		content  string // 文本或 Markdown
		markdown bool   // 是否使用 Markdown 能力
	}{
		{"纯文本", "你好 👋", false},
		{"代码块", "```go\nprint(\"hi\")\n```", true},
		{"表格", "| Name |\n| --- |\n| Hi |", true},
	} {
		t.Run(trial.name, func(t *testing.T) {
			request := imageRequest{Content: trial.content, canvasOptions: canvasOptions{
				FontSize: 32, Width: 640, AutoWidth: true, FontColor: "#202124", BGColor: "#FFFFFF",
			}}
			data, err := renderImage(t.Context(), instance.fonts, request, trial.markdown)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if width := decoded.Bounds().Dx(); width >= request.Width || width < 128 {
				t.Fatalf("自动宽度 %d 未收窄至内容范围", width)
			}
		})
	}
	request := imageRequest{Content: "你好 👋", canvasOptions: canvasOptions{
		FontSize: 32, Width: 640, FontColor: "#202124", BGColor: "#FFFFFF",
	}}
	data, err := renderImage(t.Context(), instance.fonts, request, false)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil || decoded.Bounds().Dx() != request.Width {
		t.Fatalf("显式宽度未保持固定: %v, %v", decoded, err)
	}
}

// TestMarkdownStyles 验证语法标记不被当作原文绘制，内嵌字重和斜体确实改变输出
func TestMarkdownStyles(t *testing.T) {
	instance := &renderPlugin{fonts: newFontLibrary(t.TempDir())}
	plain := invokePNG(t, instance, markdownCapabilityName, "Hello")
	if !bytes.Equal(plain, invokePNG(t, instance, markdownCapabilityName, "![Hello](file:///missing.png)")) {
		t.Error("图片应只显示替代文字")
	}
	for _, content := range []string{"**Hello**", "*Hello*", "# Hello", "`Hello`", "[Hello](https://example.org)", "~~Hello~~"} {
		if bytes.Equal(plain, invokePNG(t, instance, markdownCapabilityName, content)) {
			t.Errorf("样式未生效: %s", content)
		}
	}
	if !bytes.Equal(plain, invokePNG(t, instance, markdownCapabilityName, "<b>Hello</b>")) {
		t.Error("不应执行或显示 HTML 标记")
	}
}

// TestFontOverrides 验证四个槽位独立覆盖，空文件、坏文件和缺字分别回退
func TestFontOverrides(t *testing.T) {
	directory := t.TempDir()
	base := &renderPlugin{fonts: newFontLibrary(directory)}
	for _, name := range []string{"regular.ttf", "bold.ttf", "italic.ttf", "emoji.ttf"} {
		data := goregular.TTF
		if name == "italic.ttf" {
			data = nil
		}
		if name == "emoji.ttf" {
			data = []byte("invalid")
		}
		if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	builtin := &renderPlugin{fonts: newFontLibrary(t.TempDir())}
	for _, trial := range []struct {
		content string // 测试文本或 Markdown
		same    bool   // 是否应与内嵌字体输出相同
	}{
		{"Hello", false}, {"**Hello**", false}, {"*Hello*", true}, {"中文", true}, {"👋", true},
	} {
		got := invokePNG(t, base, markdownCapabilityName, trial.content)
		want := invokePNG(t, builtin, markdownCapabilityName, trial.content)
		if bytes.Equal(got, want) != trial.same {
			t.Errorf("覆盖/回退顺序错误: %s", trial.content)
		}
	}
	for _, name := range []string{"italic.ttf", "emoji.ttf"} {
		data := goregular.TTF
		if name == "emoji.ttf" {
			data = embeddedRegular
		}
		if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reloaded := &renderPlugin{fonts: newFontLibrary(directory)}
	for _, content := range []string{"*Hello*", "♥"} {
		if bytes.Equal(invokePNG(t, reloaded, markdownCapabilityName, content), invokePNG(t, builtin, markdownCapabilityName, content)) {
			t.Errorf("有效自定义字体未优先使用: %s", content)
		}
	}
}

// TestRenderLimits 验证两种能力都遵守取消和画布限制
func TestRenderLimits(t *testing.T) {
	instance := &renderPlugin{fonts: newFontLibrary(t.TempDir())}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, markdown := range []bool{false, true} {
		request := imageRequest{Content: strings.Repeat("字字字字字字\n", 1000), canvasOptions: canvasOptions{
			FontSize: 72, Width: 240, FontColor: "#000000", BGColor: "#FFFFFF",
		}}
		if _, err := renderImage(ctx, instance.fonts, request, markdown); !errors.Is(err, context.Canceled) {
			t.Fatalf("未响应请求取消: %v", err)
		}
		if _, err := renderImage(t.Context(), instance.fonts, request, markdown); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("未执行画布限制: %v", err)
		}
	}
}
