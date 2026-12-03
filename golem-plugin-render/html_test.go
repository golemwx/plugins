package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/netip"
	"strings"
	"testing"

	capabilitytype "github.com/golemwx/sdk/types/capability"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubRemoteImageFetcher struct {
	data []byte
	err  error
	urls []string
}

func (fetcher *stubRemoteImageFetcher) Fetch(_ context.Context, source string) ([]byte, error) {
	fetcher.urls = append(fetcher.urls, source)
	return fetcher.data, fetcher.err
}

// TestDecodeHTMLRequest 验证 HTML 请求默认值和输入校验
func TestDecodeHTMLRequest(t *testing.T) {
	request, err := decodeHTMLRequest([]byte(`{"html":"<h1>你好</h1>"}`))
	if err != nil || request.Width != defaultHTMLWidth || request.Height != defaultHTMLHeight || request.TailwindVersion != "v3" {
		t.Fatalf("HTML 默认参数不正确: %+v, %v", request, err)
	}

	for _, payload := range []string{
		`{}`, `{"html":" "}`, `{"html":"<p>ok</p>","unknown":1}`,
		`{"html":"<p>ok</p>"}{}`, `{"html":"<p>ok</p>","width":4097}`,
		`{"html":"<p>ok</p>","tailwind_version":"v5"}`,
	} {
		if _, err := decodeHTMLRequest([]byte(payload)); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s 应为 InvalidArgument，实际错误 %v", payload, err)
		}
	}
	if _, err := decodeHTMLRequest([]byte(strings.Repeat(" ", maxTextBytes+1))); status.Code(err) != codes.InvalidArgument {
		t.Errorf("超大载荷应为 InvalidArgument，实际错误 %v", err)
	}
}

// TestPrepareHTMLInlinesImagesAndRemovesActiveContent 验证只保留安全的样式和图片
func TestPrepareHTMLInlinesImagesAndRemovesActiveContent(t *testing.T) {
	fetcher := &stubRemoteImageFetcher{data: testSolidPNG(color.RGBA{R: 255, A: 255})}
	prepared, err := prepareHTML(t.Context(), `<html class="bg-slate-100"><head><style>.x { color:red }</style><script>evil()</script></head><body><div class="w-[999999px] text-[999999px]" style="font-size:24px;width:999999px;background-image:url(https://bad.example/x);font:22px RemoteFont"><img class="w-16 h-16" src="https://images.example/pixel.png" onerror="evil()"/><code>safe font</code></div><iframe src="https://bad.example"></iframe></body></html>`, fetcher, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(fetcher.urls) != 1 || fetcher.urls[0] != "https://images.example/pixel.png" {
		t.Fatalf("远程图片请求不正确: %v", fetcher.urls)
	}
	if strings.Contains(prepared, "<style") || strings.Contains(prepared, "<script") || strings.Contains(prepared, "<iframe") || strings.Contains(prepared, "onerror") || strings.Contains(prepared, "bad.example") || strings.Contains(prepared, "999999") || strings.Contains(prepared, "RemoteFont") {
		t.Fatalf("HTML 清理后仍保留了有害内容: %s", prepared)
	}
	if !strings.Contains(prepared, "data:image/png;base64,") || !strings.Contains(prepared, "Golem Render") {
		t.Fatalf("图片未内嵌或 CJK 字体未设置: %s", prepared)
	}
	if !strings.Contains(prepared, `<code style="font-family:&#39;Golem Render&#39;">safe font</code>`) {
		t.Fatalf("代码字体未限制在插件字体内: %s", prepared)
	}
}

// TestPrepareHTMLFallsBackForMissingHangul 验证韩文字体缺字时插入内嵌兜底字体
func TestPrepareHTMLFallsBackForMissingHangul(t *testing.T) {
	fonts := newFontLibrary(t.TempDir())
	sources := fonts.load[regularFont]()
	var missing rune
	for character := rune(0xAC00); character <= 0xD7A3; character++ {
		if !hasFontGlyph(sources.custom, character) && !hasFontGlyph(sources.builtin, character) {
			missing = character
			break
		}
	}
	if missing == 0 {
		t.Skip("内嵌主字体包含全部韩文音节")
	}
	prepared, err := prepareHTML(t.Context(), string(missing), &stubRemoteImageFetcher{}, fonts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prepared, "Golem Hangul") || !strings.Contains(prepared, string(missing)) {
		t.Fatalf("韩文字形 %U 未使用兜底字体（字体标记=%v，原字形=%v）", missing, strings.Contains(prepared, "Golem Hangul"), strings.Contains(prepared, string(missing)))
	}
	instance := &renderPlugin{fonts: fonts, fontDirectory: t.TempDir()}
	rendered, err := instance.renderHTML(t.Context(), htmlImageRequest{
		HTML: "before" + string(missing) + "after", Width: 320, Height: 100,
	})
	if err != nil {
		t.Fatalf("渲染兜底韩文字形: %v", err)
	}
	canvas, err := png.Decode(bytes.NewReader(rendered))
	if err != nil {
		t.Fatal(err)
	}
	darkPixels := 0
	for row := range canvas.Bounds().Dy() {
		for column := range canvas.Bounds().Dx() {
			red, green, blue, _ := canvas.At(column, row).RGBA()
			if max(red, green, blue) < 0x8000 {
				darkPixels++
			}
		}
	}
	if darkPixels < 20 {
		t.Fatalf("韩文字体兜底未绘制可见字形: 深色像素 %d", darkPixels)
	}
	text := strings.Repeat("a"+string(missing), maxHTMLNodes)
	if _, err := prepareHTML(t.Context(), text, &stubRemoteImageFetcher{}, fonts); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("HTML 韩文字体回退生成节点限制未生效: %v", err)
	}
}

// TestRenderHTMLWithTailwindAndRemoteImage 验证 HTML 能力合成图片且 emoji 不需要远程资源
func TestRenderHTMLWithTailwindAndRemoteImage(t *testing.T) {
	fetcher := &stubRemoteImageFetcher{data: testSolidPNG(color.RGBA{R: 255, A: 255})}
	instance := &renderPlugin{fontDirectory: t.TempDir(), imageFetcher: fetcher}
	request, err := decodeHTMLRequest([]byte(`{"html":"<body class='bg-slate-100'><main class='flex items-center gap-4 p-8'><img src='https://images.example/red.png' style='width:64px;height:64px'/><h1>你好，HTML 渲染</h1></main></body>","width":320,"height":200}`))
	if err != nil {
		t.Fatal(err)
	}
	result, err := instance.OnCapability(t.Context(), &capabilitytype.Request{
		Name: htmlCapabilityName, Format: jsonContentType,
		Payload: []byte(`{"html":"<body class='bg-slate-100'><main class='flex items-center gap-4 p-8'><img src='https://images.example/red.png' style='width:64px;height:64px'/><h1>你好，HTML 渲染，한국어 안녕하세요 👋</h1></main></body>","width":320,"height":200}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.GetFormat() != pngContentType || len(fetcher.urls) != 1 || fetcher.urls[0] != "https://images.example/red.png" {
		t.Fatalf("返回类型或远程图片请求错误: %s %v", result.GetFormat(), fetcher.urls)
	}
	decoded, err := png.Decode(bytes.NewReader(result.GetPayload()))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != request.Width || decoded.Bounds().Dy() != request.Height {
		t.Fatalf("输出尺寸错误: %v", decoded.Bounds())
	}
	var redPixels int
	for y := range decoded.Bounds().Dy() {
		for x := range decoded.Bounds().Dx() {
			red, green, blue, _ := decoded.At(x, y).RGBA()
			if red > 0xB000 && green < 0x5000 && blue < 0x5000 {
				redPixels++
			}
		}
	}
	if redPixels < 500 {
		t.Fatalf("远程红色图片未合成到渲染结果，匹配像素: %d", redPixels)
	}
}

// TestPrepareHTMLSanitizesAndInlinesRemoteSVG 验证 SVG 图片清理及绘制
func TestPrepareHTMLSanitizesAndInlinesRemoteSVG(t *testing.T) {
	fetcher := &stubRemoteImageFetcher{data: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><script>evil()</script><rect width="16" height="16" fill="#00ff00"/><image href="https://169.254.169.254/latest/meta-data/"/><foreignObject><iframe src="https://internal.example"/></foreignObject></svg>`)}
	prepared, err := prepareHTML(t.Context(), `<img src="https://images.example/icon.svg" style="width:64px;height:64px"/>`, fetcher, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prepared, "data:image/svg+xml;base64,") || strings.Contains(prepared, "169.254") {
		t.Fatalf("远程 SVG 未安全地内嵌: %s", prepared)
	}
	encoded := prepared[strings.Index(prepared, "data:image/svg+xml;base64,")+len("data:image/svg+xml;base64,"):]
	encoded = strings.SplitN(encoded, "\"", 2)[0]
	sanitized, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(sanitized)), "script") || strings.Contains(strings.ToLower(string(sanitized)), "foreignobject") {
		t.Fatalf("SVG 主动或不支持的内容未移除: %s", sanitized)
	}
	if !bytes.Contains(sanitized, []byte(`viewBox="0 0 16 16"`)) {
		t.Fatalf("SVG viewBox 未保留为 Ogre 需要的大小写: %s", sanitized)
	}
	result, err := (&renderPlugin{fontDirectory: t.TempDir(), imageFetcher: fetcher}).renderHTML(t.Context(), htmlImageRequest{
		HTML: `<img src="https://images.example/icon.svg" style="width:64px;height:64px"/>`, Width: 100, Height: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(result))
	if err != nil {
		t.Fatal(err)
	}
	greenPixels := 0
	for y := range decoded.Bounds().Dy() {
		for x := range decoded.Bounds().Dx() {
			red, green, blue, _ := decoded.At(x, y).RGBA()
			if green > 0xB000 && red < 0x5000 && blue < 0x5000 {
				greenPixels++
			}
		}
	}
	if greenPixels < 500 {
		t.Fatalf("SVG 远程图片没有渲染到 PNG: 匹配像素 %d", greenPixels)
	}
}

// TestPrepareHTMLLimitsAndContext 验证资源限额和取消信号
func TestPrepareHTMLLimitsAndContext(t *testing.T) {
	fetcher := &stubRemoteImageFetcher{data: testSolidPNG(color.RGBA{G: 255, A: 255})}
	var images strings.Builder
	for range maxRemoteImages + 1 {
		images.WriteString(`<img src="https://images.example/pixel.png"/>`)
	}
	if _, err := prepareHTML(t.Context(), images.String(), fetcher, nil); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("远程图片数量限制未生效: %v", err)
	}

	fetcher = &stubRemoteImageFetcher{data: testSolidPNG(color.RGBA{G: 255, A: 255})}
	var elements strings.Builder
	for range maxHTMLNodes {
		elements.WriteString("<span>x</span>")
	}
	if _, err := prepareHTML(t.Context(), elements.String(), fetcher, nil); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("HTML 元素数量限制未生效: %v", err)
	}

	var deeplyNested strings.Builder
	for range maxHTMLDepth + 1 {
		deeplyNested.WriteString("<div>")
	}
	deeplyNested.WriteString("x")
	for range maxHTMLDepth + 1 {
		deeplyNested.WriteString("</div>")
	}
	if _, err := prepareHTML(t.Context(), deeplyNested.String(), fetcher, nil); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("HTML 深度限制未生效: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fetcher = &stubRemoteImageFetcher{err: context.Canceled}
	if _, err := prepareHTML(ctx, `<img src="https://images.example/pixel.png"/>`, fetcher, nil); status.Code(err) != codes.Canceled {
		t.Fatalf("取消上下文未传递: %v", err)
	}

	var emojiHTML strings.Builder
	for range maxHTMLEmojis + 1 {
		emojiHTML.WriteString("👋")
	}
	if _, err := prepareHTML(t.Context(), emojiHTML.String(), fetcher, nil); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("emoji 数量限制未生效: %v", err)
	}
}

// TestRemoteImageURLSafety 验证远程图片地址策略
func TestRemoteImageURLSafety(t *testing.T) {
	for _, source := range []string{
		"http://127.0.0.1/image.png", "http://10.0.0.5/image.png", "http://169.254.169.254/latest/meta-data/",
		"http://[::1]/image.png", "http://localhost/image.png", "file:///etc/passwd",
		"https://user:pass@example.com/image.png", "https://example.com:8443/image.png",
		"https://example.com/" + strings.Repeat("a", maxRemoteImageURLBytes),
	} {
		if _, err := parseRemoteImageURL(source); !errors.Is(err, errUnsafeRemoteImageURL) {
			t.Errorf("应拒绝不安全 URL %q，实际错误 %v", source, err)
		}
	}
	for _, source := range []string{"https://example.com/image.png", "http://example.com:80/image.png"} {
		if _, err := parseRemoteImageURL(source); err != nil {
			t.Errorf("应接受公网 HTTP(S) URL %q: %v", source, err)
		}
	}
	for _, address := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "::1", "fc00::1", "8.8.8.8", "2606:4700:4700::1111"} {
		if got := isPublicRemoteImageIP(netip.MustParseAddr(address)); got != (address == "8.8.8.8" || address == "2606:4700:4700::1111") {
			t.Errorf("isPublicRemoteImageIP(%s) = %v", address, got)
		}
	}
	fetcher := publicRemoteImageFetcher{}
	if _, err := fetcher.Fetch(t.Context(), "http://127.0.0.1/private"); !errors.Is(err, errUnsafeRemoteImageURL) {
		t.Fatalf("公网抓取器应拒绝私网目标: %v", err)
	}
}

// TestDecodeRasterDataURIAndDimensions 验证图片格式和尺寸限制
func TestDecodeRasterDataURIAndDimensions(t *testing.T) {
	data := testSolidPNG(color.RGBA{B: 255, A: 255})
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	decoded, mediaType, err := decodeRasterDataURI(uri)
	if err != nil || mediaType != "image/png" || !bytes.Equal(decoded, data) {
		t.Fatalf("PNG data URI 解析失败: %s %v", mediaType, err)
	}
	for _, value := range []string{"data:image/svg+xml;base64,PHN2Zy8+", "data:image/gif;base64,R0lGODlh", "data:image/png;base64,not-base64"} {
		if _, _, err := decodeRasterDataURI(value); err == nil {
			t.Errorf("应拒绝非支持图片 data URI: %s", value)
		}
	}
	if _, err := rasterImageType(nil); !errors.Is(err, errRemoteImageTooLarge) {
		t.Errorf("空图片数据应被拒绝: %v", err)
	}
	for _, source := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16" fill="#ff0000"/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 999999 999999"><rect/></svg>`,
		`<!DOCTYPE svg [<!ENTITY x SYSTEM "file:///etc/passwd">]><svg>&x;</svg>`,
	} {
		_, err := sanitizeHTMLSVG([]byte(source))
		if strings.Contains(source, "999999") || strings.Contains(source, "DOCTYPE") {
			if err == nil {
				t.Errorf("应拒绝超限或含 DTD 的 SVG: %s", source)
			}
		} else if err != nil {
			t.Errorf("简单 SVG 应可处理: %v", err)
		}
	}
}

// testSolidPNG 生成用于像素断言的纯色测试图
func testSolidPNG(fill color.RGBA) []byte {
	var output bytes.Buffer
	canvas := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			canvas.SetRGBA(x, y, fill)
		}
	}
	if err := png.Encode(&output, canvas); err != nil {
		panic(err)
	}
	return output.Bytes()
}
