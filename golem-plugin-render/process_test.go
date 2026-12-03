//go:build integration

package main

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/golemwx/sdk/frame"
	capabilitytype "github.com/golemwx/sdk/types/capability"
)

// TestStandaloneRender 验证独立二进制可经 SDK 渲染三种 PNG 能力
func TestStandaloneRender(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "golem-plugin-render")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.CommandContext(ctx, "go", "build", "-mod=readonly", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("构建插件: %v\n%s", err, output)
	}
	services, err := frame.NewServices()
	if err != nil {
		t.Fatal(err)
	}
	client, err := frame.Open(ctx, binary, services, frame.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string // 全局能力名称
		body      string // 请求原文
		autoWidth bool   // 是否验证内容自适应宽度
	}{
		{textCapabilityName, `{"text":"你好，世界！ 👋\nこんにちは、世界 🌸\n안녕, 세상! 🎉","width":640,"font_size":32}`, false},
		{markdownCapabilityName, `{"markdown":"# 春日散步 🌸\n\n**东京**的樱花开了。*Let's go!*\n\n> 花见日和，日本語与 한국어 同行。\n\n- [x] 带上相机 📷\n- [ ] 去公园野餐 🍙\n\n| 地点 | 时间 |\n| :--- | ---: |\n| 上野公园 | 10:30 |","width":640,"font_size":28}`, false},
		{textCapabilityName, `{"text":"短文本 👋","width":640,"auto_width":true}`, true},
	}
	for _, trial := range cases {
		result, err := client.Capability(ctx, &capabilitytype.Request{
			Name: trial.name, Format: jsonContentType, Payload: []byte(trial.body),
		})
		if err != nil || result.GetFormat() != pngContentType {
			t.Fatalf("%s: %v, %s", trial.name, err, result.GetFormat())
		}
		expectedWidth := 640
		if trial.autoWidth {
			expectedWidth = 0
		}
		bounds := checkColorPNG(t, result.GetPayload(), expectedWidth)
		filename := trial.name + ".png"
		if trial.autoWidth {
			if bounds.Dx() >= 640 {
				t.Fatalf("自动宽度未收窄: %s", bounds)
			}
			filename = "render.image.text-auto-width.png"
		}
		if err := os.WriteFile(filepath.Join(t.ArtifactDir(), filename), result.GetPayload(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	htmlResult, err := client.Capability(ctx, &capabilitytype.Request{
		Name: htmlCapabilityName, Format: jsonContentType,
		Payload: []byte(`{"html":"<body class='bg-slate-100'><main class='flex flex-col gap-4 p-8'><div class='flex items-center gap-3 text-xl font-bold'>你好！日本語 한국어 👋</div><img src='https://httpbin.org/image/png' style='width:160px;height:120px;object-fit:contain'/></main></body>","width":640,"height":300,"tailwind_version":"v4"}`),
	})
	if err != nil || htmlResult.GetFormat() != pngContentType {
		t.Fatalf("%s: %v, %s", htmlCapabilityName, err, htmlResult.GetFormat())
	}
	imageBounds := checkColorPNG(t, htmlResult.GetPayload(), 640)
	if imageBounds.Dy() != 300 {
		t.Fatalf("HTML 图片画布尺寸错误: %s", imageBounds)
	}
	htmlImage, err := png.Decode(bytes.NewReader(htmlResult.GetPayload()))
	if err != nil {
		t.Fatal(err)
	}
	var emojiPixels, remoteImagePixels int
	for row := range imageBounds.Dy() {
		for column := range imageBounds.Dx() {
			red, green, blue, _ := htmlImage.At(column, row).RGBA()
			if red > 0xB000 && green > 0x7000 && green < red && blue < 0x5000 {
				emojiPixels++
			}
			if row >= 80 && column >= 16 && column < 208 && max(red, green, blue)-min(red, green, blue) > 0x4000 {
				remoteImagePixels++
			}
		}
	}
	if emojiPixels < 32 || remoteImagePixels < 500 {
		t.Fatalf("HTML 缺少彩色 emoji 或公网图片: emoji 像素 %d，远程图片像素 %d", emojiPixels, remoteImagePixels)
	}
	if err := os.WriteFile(filepath.Join(t.ArtifactDir(), "render.image.html.png"), htmlResult.GetPayload(), 0o600); err != nil {
		t.Fatal(err)
	}
}
