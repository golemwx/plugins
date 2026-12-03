package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golemwx/sdk/capability"
	"github.com/macawls/ogre/v3"
	ogrefont "github.com/macawls/ogre/v3/font"
	"golang.org/x/image/font/sfnt"
	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	defaultHTMLWidth        = 1200
	defaultHTMLHeight       = 630
	maxHTMLDimension        = 4096
	maxHTMLPixels           = 16 << 20
	maxHTMLNodes            = 1000
	maxHTMLDepth            = 128
	maxHTMLAttributes       = 64
	maxHTMLClasses          = 128
	maxRemoteImages         = 20
	maxRemoteImageBytes     = 4 << 20
	maxRemoteImagesBytes    = 12 << 20
	maxRemoteImageDimension = 8192
	maxRemoteImagesPixels   = 16 << 20
	maxRemoteImageURLBytes  = 2048
	maxHTMLEmojis           = 12
	remoteImageTimeout      = 5 * time.Second
	remoteImagesTimeout     = 15 * time.Second
	htmlFontFamily          = "Golem Render"
	htmlHangulFontFamily    = "Golem Hangul"
)

var (
	errUnsafeRemoteImageURL = errors.New("remote image URL is not allowed")
	errRemoteImageTooLarge  = errors.New("remote image exceeds size limits")
	errInvalidRasterImage   = errors.New("image must be a supported PNG or JPEG")
	blockedRemoteImageNets  = [...]netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2002::/16"),
	}
	tailwindArbitraryDimension = regexp.MustCompile(`(?i)^(?:w|h|min-w|max-w|min-h|max-h|size|basis)-\[(.+)\]$`)
)

type htmlImageRequest struct {
	HTML            string `json:"html"`                                    // HTML 文档或片段
	Width           int    `json:"width" validate:"gte=1,lte=4096"`         // 画布宽度
	Height          int    `json:"height" validate:"gte=1,lte=4096"`        // 画布高度
	TailwindVersion string `json:"tailwind_version" validate:"oneof=v3 v4"` // Tailwind 工具类版本
}

type remoteImageFetcher interface {
	Fetch(context.Context, string) ([]byte, error)
}

type publicRemoteImageFetcher struct{}

type htmlPreparation struct {
	ctx            context.Context
	fetcher        remoteImageFetcher
	remoteCount    int
	remoteBytes    int
	remotePixels   int64
	emojiCount     int
	generatedNodes int
	imageDataURI   map[string]string
	fonts          *fontLibrary
	hangulGlyphs   map[rune]bool
	emojiPage      *renderPage
	emojiDataURI   map[rune]string
}

// decodeHTMLRequest validates the HTML request and applies safe canvas defaults.
func decodeHTMLRequest(payload []byte) (htmlImageRequest, error) {
	var request htmlImageRequest
	if len(payload) == 0 || len(payload) > maxTextBytes || !utf8.Valid(payload) {
		return request, status.Error(codes.InvalidArgument, "HTML 请求载荷为空、过大或不是有效 UTF-8")
	}

	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, status.Error(codes.InvalidArgument, "HTML 请求载荷不符合 JSON 契约")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return request, status.Error(codes.InvalidArgument, "HTML 请求包含多余 JSON 内容")
	}
	if strings.TrimSpace(request.HTML) == "" {
		return request, status.Error(codes.InvalidArgument, "HTML 内容不能为空")
	}
	if request.Width == 0 {
		request.Width = defaultHTMLWidth
	}
	if request.Height == 0 {
		request.Height = defaultHTMLHeight
	}
	if request.TailwindVersion == "" {
		request.TailwindVersion = "v3"
	}
	if err := requestValidator.Struct(request); err != nil {
		return request, status.Error(codes.InvalidArgument, "HTML 画布尺寸无效或 Tailwind 版本不是 v3/v4")
	}
	if request.Width*request.Height > maxHTMLPixels {
		return request, status.Error(codes.InvalidArgument, "HTML 画布超过像素上限")
	}
	return request, nil
}

// renderHTML sanitizes remote resources and renders HTML into a bounded PNG.
func (instance *renderPlugin) renderHTML(ctx context.Context, request htmlImageRequest) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	instance.htmlSlotsOnce.Do(func() { instance.htmlRenderSlots = make(chan struct{}, 1) })
	select {
	case instance.htmlRenderSlots <- struct{}{}:
		defer func() { <-instance.htmlRenderSlots }()
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	fetcher := instance.imageFetcher
	if fetcher == nil {
		fetcher = publicRemoteImageFetcher{}
	}
	resourceContext, cancel := context.WithTimeout(ctx, remoteImagesTimeout)
	defer cancel()

	prepared, err := prepareHTML(resourceContext, request.HTML, fetcher, instance.fonts)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	renderer, err := instance.getHTMLRenderer()
	if err != nil {
		return nil, status.Error(codes.Internal, "HTML 渲染器初始化失败")
	}
	result, err := renderer.Render(prepared, ogre.Options{
		Width:           request.Width,
		Height:          request.Height,
		Format:          ogre.FormatPNG,
		MaxElements:     maxHTMLNodes,
		TailwindVersion: ogre.TailwindVersion(request.TailwindVersion),
		EmojiProvider:   "none",
	})
	if err != nil {
		if strings.Contains(err.Error(), "maximum element count") {
			return nil, status.Error(codes.ResourceExhausted, "HTML 元素数量超过限制")
		}
		return nil, status.Error(codes.InvalidArgument, "HTML 内容或布局无法渲染")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(result.Data) > capability.MaxPayloadBytes {
		return nil, status.Error(codes.ResourceExhausted, "HTML PNG 超过 SDK 能力载荷上限")
	}
	return result.Data, nil
}

// getHTMLRenderer loads the embedded or overridden CJK font faces once.
func (instance *renderPlugin) getHTMLRenderer() (*ogre.Renderer, error) {
	instance.htmlRendererOnce.Do(func() {
		renderer := ogre.NewRenderer()
		fonts := [...]struct {
			file   string
			name   string
			weight int
			style  string
			data   []byte
		}{
			{file: "regular.ttf", name: htmlFontFamily, weight: 400, style: "normal", data: embeddedRegular},
			{file: "bold.ttf", name: htmlFontFamily, weight: 700, style: "normal", data: embeddedBold},
			{file: "italic.ttf", name: htmlFontFamily, weight: 400, style: "italic", data: embeddedItalic},
		}
		for _, font := range fonts {
			custom := instance.loadHTMLFont(font.file)
			if len(custom) != 0 {
				if err := renderer.LoadFont(ogre.FontSource{
					Name: font.name, Weight: font.weight, Style: font.style, Data: custom,
				}); err == nil {
					continue
				}
			}
			if err := renderer.LoadFont(ogre.FontSource{
				Name: font.name, Weight: font.weight, Style: font.style, Data: font.data,
			}); err != nil {
				instance.htmlRendererErr = err
				return
			}
		}
		if err := renderer.LoadFont(ogre.FontSource{
			Name: htmlHangulFontFamily, Weight: 400, Style: "normal", Data: embeddedHangul,
		}); err != nil {
			instance.htmlRendererErr = err
			return
		}
		instance.htmlRenderer = renderer
	})
	return instance.htmlRenderer, instance.htmlRendererErr
}

// loadHTMLFont reads a valid per-style font override when one is configured.
func (instance *renderPlugin) loadHTMLFont(filename string) []byte {
	if instance.fontDirectory == "" {
		return nil
	}
	data, err := readFontFile(filepath.Join(instance.fontDirectory, filename))
	if err != nil || len(data) == 0 {
		return nil
	}
	if _, err := parseFont(data, false); err != nil {
		return nil
	}
	return data
}

// prepareHTML extracts the document body, sanitizes resources, and inlines safe images.
func prepareHTML(ctx context.Context, source string, fetcher remoteImageFetcher, fonts *fontLibrary) (string, error) {
	document, err := nethtml.Parse(strings.NewReader(source))
	if err != nil {
		return "", status.Error(codes.InvalidArgument, "HTML 文档解析失败")
	}
	body := findHTMLNode(document, "body")
	if body == nil {
		return "", status.Error(codes.InvalidArgument, "HTML 文档缺少 body")
	}
	if countHTMLNodes(document) > maxHTMLNodes {
		return "", status.Error(codes.ResourceExhausted, "HTML 元素数量超过限制")
	}
	if fetcher == nil {
		fetcher = publicRemoteImageFetcher{}
	}
	if fonts == nil {
		fonts = newFontLibrary("")
	}

	classNames := make([]string, 0, 2)
	styleValues := make([]string, 0, 2)
	for _, tag := range []string{"html", "body"} {
		root := findHTMLNode(document, tag)
		if root == nil {
			continue
		}
		for _, attribute := range root.Attr {
			switch strings.ToLower(attribute.Key) {
			case "class":
				classNames = append(classNames, attribute.Val)
			case "style":
				styleValues = append(styleValues, attribute.Val)
			}
		}
	}
	rootStyle := sanitizeInlineStyle(strings.Join(styleValues, ";"))
	rootStyle = strings.TrimSuffix(rootStyle, ";") + ";width:100%;height:100%;font-family:'" + htmlFontFamily + "'"
	wrapper := &nethtml.Node{
		Type:     nethtml.ElementNode,
		Data:     "div",
		DataAtom: atom.Div,
		Attr: []nethtml.Attribute{
			{Key: "class", Val: strings.Join(classNames, " ")},
			{Key: "style", Val: rootStyle},
		},
	}
	for child := body.FirstChild; child != nil; {
		next := child.NextSibling
		body.RemoveChild(child)
		wrapper.AppendChild(child)
		child = next
	}
	state := &htmlPreparation{
		ctx: ctx, fetcher: fetcher, imageDataURI: make(map[string]string),
		fonts: fonts, hangulGlyphs: make(map[rune]bool),
		emojiPage: &renderPage{
			fonts: fonts, fg: color.RGBA{A: 255}, faces: make(map[faceKey][]openedFont),
		},
		emojiDataURI: make(map[rune]string),
	}
	defer state.emojiPage.close()
	if err := state.sanitizeNode(wrapper, false); err != nil {
		return "", err
	}
	if countHTMLNodes(wrapper) > maxHTMLNodes {
		return "", status.Error(codes.ResourceExhausted, "HTML 结构或生成内容超过限制")
	}
	var output bytes.Buffer
	if err := nethtml.Render(&output, wrapper); err != nil {
		return "", status.Error(codes.InvalidArgument, "HTML 序列化失败")
	}
	return output.String(), nil
}

// sanitizeNode removes unsupported active content and restricts image references.
func (state *htmlPreparation) sanitizeNode(node *nethtml.Node, insideSVG bool) error {
	if node.Type != nethtml.ElementNode {
		if node.Type == nethtml.TextNode {
			return state.expandEmojiText(node)
		}
		return state.sanitizeChildren(node, insideSVG)
	}
	if len(node.Attr) > maxHTMLAttributes {
		return status.Error(codes.ResourceExhausted, "HTML 单个元素的属性数量超过限制")
	}
	insideSVG = insideSVG || node.Data == "svg"
	attributes := node.Attr[:0]
	for _, attribute := range node.Attr {
		key := strings.ToLower(attribute.Key)
		value := strings.TrimSpace(attribute.Val)
		switch {
		case strings.HasPrefix(key, "on"), key == "srcset", key == "poster":
			continue
		case key == "style":
			attribute.Val = sanitizeInlineStyle(attribute.Val)
			if attribute.Val == "" {
				continue
			}
		case key == "class":
			attribute.Val = sanitizeTailwindClasses(attribute.Val)
			if attribute.Val == "" {
				continue
			}
		case key == "src":
			if node.Data != "img" {
				continue
			}
			imageData, err := state.inlineImage(value)
			if err != nil {
				return err
			}
			if imageData == "" {
				continue
			}
			attribute.Val = imageData
		case key == "width" || key == "height":
			if !safeDimensionValue(value, maxHTMLDimension) {
				continue
			}
		case insideSVG && (key == "href" || strings.HasSuffix(key, ":href")):
			if !strings.HasPrefix(value, "#") {
				continue
			}
		}
		if key == "href" || strings.HasSuffix(key, ":href") {
			if !insideSVG || !strings.HasPrefix(value, "#") {
				continue
			}
		}
		attributes = append(attributes, attribute)
	}
	node.Attr = attributes
	if node.Data == "code" || node.Data == "pre" {
		setHTMLFontFamily(node)
	}
	return state.sanitizeChildren(node, insideSVG)
}

// setHTMLFontFamily prevents Ogre from fetching an untrusted monospace web font.
func setHTMLFontFamily(node *nethtml.Node) {
	for index := range node.Attr {
		if strings.EqualFold(node.Attr[index].Key, "style") {
			node.Attr[index].Val = strings.TrimSuffix(node.Attr[index].Val, ";") + ";font-family:'" + htmlFontFamily + "'"
			return
		}
	}
	node.Attr = append(node.Attr, nethtml.Attribute{Key: "style", Val: "font-family:'" + htmlFontFamily + "'"})
}

// expandEmojiText 将 emoji 字形以内嵌图片插入，组合字形可回退到 Twemoji
func (state *htmlPreparation) expandEmojiText(node *nethtml.Node) error {
	if node.Parent == nil {
		return nil
	}
	segments := splitHTMLEmojiText(node.Data)
	if len(segments) == 1 && !segments[0].emoji {
		needsFallback := false
		for _, character := range node.Data {
			if unicode.Is(unicode.Hangul, character) && state.needsHangulFallback(character) {
				needsFallback = true
				break
			}
		}
		if !needsFallback {
			return nil
		}
	}
	if err := state.reserveGeneratedHTMLNodes(1); err != nil {
		return err
	}
	replacement := &nethtml.Node{Type: nethtml.ElementNode, Data: "span", DataAtom: atom.Span}
	for _, segment := range segments {
		if !segment.emoji {
			if segment.text == "" {
				continue
			}
			if err := state.insertTextWithHangulFallback(replacement, segment.text); err != nil {
				return err
			}
			continue
		}
		state.emojiCount++
		if state.emojiCount > maxHTMLEmojis {
			return status.Error(codes.ResourceExhausted, "HTML emoji 数量超过渲染限制")
		}
		character, length := utf8.DecodeRuneInString(segment.text)
		var imageData string
		if suffix := segment.text[length:]; suffix == "" || suffix == "\uFE0F" {
			imageData = state.emojiImage(character)
		}
		if imageData == "" {
			var err error
			imageData, err = state.inlineImage(ogrefont.TwemojiPNGURL(segment.text))
			if err != nil {
				return err
			}
			if imageData == "" {
				if err := state.insertTextWithHangulFallback(replacement, segment.text); err != nil {
					return err
				}
				continue
			}
		}
		if err := state.reserveGeneratedHTMLNodes(1); err != nil {
			return err
		}
		imageNode := &nethtml.Node{
			Type: nethtml.ElementNode, Data: "img", DataAtom: atom.Img,
			Attr: []nethtml.Attribute{
				{Key: "src", Val: imageData},
				{Key: "style", Val: "width:1em;height:1em;vertical-align:-0.15em"},
			},
		}
		replacement.AppendChild(imageNode)
	}
	node.Parent.InsertBefore(replacement, node)
	node.Parent.RemoveChild(node)
	return nil
}

// insertTextWithHangulFallback 为主字体缺字的韩文应用内嵌兜底字体
func (state *htmlPreparation) insertTextWithHangulFallback(parent *nethtml.Node, text string) error {
	var regularText strings.Builder
	var fallbackText strings.Builder
	flushRegular := func() error {
		if regularText.Len() == 0 {
			return nil
		}
		if err := state.reserveGeneratedHTMLNodes(1); err != nil {
			return err
		}
		parent.AppendChild(&nethtml.Node{Type: nethtml.TextNode, Data: regularText.String()})
		regularText.Reset()
		return nil
	}
	flushFallback := func() error {
		if fallbackText.Len() == 0 {
			return nil
		}
		if err := state.reserveGeneratedHTMLNodes(2); err != nil {
			return err
		}
		fallback := &nethtml.Node{
			Type: nethtml.ElementNode, Data: "span", DataAtom: atom.Span,
			Attr: []nethtml.Attribute{{Key: "style", Val: "font-family:'" + htmlHangulFontFamily + "'"}},
		}
		fallback.AppendChild(&nethtml.Node{Type: nethtml.TextNode, Data: fallbackText.String()})
		parent.AppendChild(fallback)
		fallbackText.Reset()
		return nil
	}
	for _, character := range text {
		if unicode.Is(unicode.Hangul, character) && state.needsHangulFallback(character) {
			if err := flushRegular(); err != nil {
				return err
			}
			fallbackText.WriteRune(character)
			continue
		}
		if err := flushFallback(); err != nil {
			return err
		}
		regularText.WriteRune(character)
	}
	if err := flushRegular(); err != nil {
		return err
	}
	return flushFallback()
}

// reserveGeneratedHTMLNodes 限制 emoji 与字体回退产生的额外节点
func (state *htmlPreparation) reserveGeneratedHTMLNodes(count int) error {
	if state.generatedNodes+count > maxHTMLNodes {
		return status.Error(codes.ResourceExhausted, "HTML 生成节点数量超过限制")
	}
	state.generatedNodes += count
	return nil
}

// needsHangulFallback 检查主字体是否缺少当前韩文字形
func (state *htmlPreparation) needsHangulFallback(character rune) bool {
	if cached, ok := state.hangulGlyphs[character]; ok {
		return cached
	}
	sources := state.fonts.load[regularFont]()
	missing := !hasFontGlyph(sources.custom, character) && !hasFontGlyph(sources.builtin, character)
	state.hangulGlyphs[character] = missing
	return missing
}

// hasFontGlyph 检查轮廓字体是否提供指定字形
func hasFontGlyph(parsed parsedFont, character rune) bool {
	if parsed.outline == nil {
		return false
	}
	var buffer sfnt.Buffer
	index, err := parsed.outline.GlyphIndex(&buffer, character)
	return err == nil && index != 0
}

// emojiImage 优先从自定义字体取字形，找不到时使用内嵌彩色字体
func (state *htmlPreparation) emojiImage(character rune) string {
	if cached, ok := state.emojiDataURI[character]; ok {
		return cached
	}
	const size = 72 // 字形位图生成字号，最终大小由 HTML em 单位决定
	state.emojiDataURI[character] = ""
	for _, face := range state.emojiPage.openFaces(faceKey{role: emojiFont, size: size}) {
		resolved, ok := face.resolve(character, size)
		if !ok {
			continue
		}
		bitmap := resolved.bitmap
		if bitmap == nil {
			canvas := image.NewRGBA(image.Rect(0, 0, size, size))
			state.emojiPage.drawLine(canvas, textLine{
				glyphs: []styledGlyph{{glyph: resolved}},
			}, 0, size*5/6, size)
			bitmap = canvas
		}
		var output bytes.Buffer
		if err := png.Encode(&output, bitmap); err != nil {
			return ""
		}
		uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(output.Bytes())
		state.emojiDataURI[character] = uri
		return uri
	}
	return ""
}

type htmlTextSegment struct {
	text  string
	emoji bool
}

// splitHTMLEmojiText separates plain text and complete emoji grapheme clusters.
func splitHTMLEmojiText(value string) []htmlTextSegment {
	runes := []rune(value)
	segments := make([]htmlTextSegment, 0, len(runes))
	var plain strings.Builder
	flushPlain := func() {
		if plain.Len() != 0 {
			segments = append(segments, htmlTextSegment{text: plain.String()})
			plain.Reset()
		}
	}
	for index := 0; index < len(runes); {
		if !isEmojiBaseRune(runes[index]) {
			plain.WriteRune(runes[index])
			index++
			continue
		}
		if !ogrefont.IsEmoji(runes[index]) && !isKeycapSequence(runes, index) {
			plain.WriteRune(runes[index])
			index++
			continue
		}
		flushPlain()
		start := index
		index = consumeEmojiComponents(runes, index)
		segments = append(segments, htmlTextSegment{text: string(runes[start:index]), emoji: true})
	}
	flushPlain()
	if len(segments) == 0 {
		return []htmlTextSegment{{}}
	}
	return segments
}

// consumeEmojiComponents extends a base through modifiers, flags, keycaps, and ZWJ joins.
func consumeEmojiComponents(runes []rune, index int) int {
	base := runes[index]
	index++
	index = consumeEmojiModifiers(runes, index)
	if isRegionalIndicator(base) && index < len(runes) && isRegionalIndicator(runes[index]) {
		index++
		index = consumeEmojiModifiers(runes, index)
	}
	if isKeycapBase(base) {
		for index < len(runes) && (runes[index] == 0xFE0E || runes[index] == 0xFE0F) {
			index++
		}
		if index < len(runes) && runes[index] == 0x20E3 {
			index++
		}
	}
	for index < len(runes) && runes[index] >= 0xE0020 && runes[index] <= 0xE007F {
		index++
	}
	for index < len(runes) && runes[index] == 0x200D && index+1 < len(runes) && isEmojiBaseRune(runes[index+1]) {
		index += 2
		index = consumeEmojiModifiers(runes, index)
		for index < len(runes) && runes[index] >= 0xE0020 && runes[index] <= 0xE007F {
			index++
		}
	}
	return index
}

// consumeEmojiModifiers includes variation selectors and skin-tone modifiers.
func consumeEmojiModifiers(runes []rune, index int) int {
	for index < len(runes) {
		character := runes[index]
		if character == 0xFE0E || character == 0xFE0F || character >= 0x1F3FB && character <= 0x1F3FF {
			index++
			continue
		}
		break
	}
	return index
}

// isEmojiBaseRune excludes joiners and selectors that only modify another codepoint.
func isEmojiBaseRune(character rune) bool {
	return character != 0x200D && character != 0x20E3 &&
		!(character >= 0xFE00 && character <= 0xFE0F) &&
		!(character >= 0xE0020 && character <= 0xE007F)
}

// isKeycapBase reports ASCII symbols that form keycap emoji sequences.
func isKeycapBase(character rune) bool {
	return character >= '0' && character <= '9' || character == '#' || character == '*'
}

// isKeycapSequence reports a base followed by optional variation and keycap marks.
func isKeycapSequence(runes []rune, index int) bool {
	if index >= len(runes) || !isKeycapBase(runes[index]) {
		return false
	}
	index++
	for index < len(runes) && (runes[index] == 0xFE0E || runes[index] == 0xFE0F) {
		index++
	}
	return index < len(runes) && runes[index] == 0x20E3
}

// isRegionalIndicator reports one regional indicator letter used by flag emoji.
func isRegionalIndicator(character rune) bool {
	return character >= 0x1F1E6 && character <= 0x1F1FF
}

// sanitizeChildren removes elements that Ogre cannot safely or meaningfully render.
func (state *htmlPreparation) sanitizeChildren(parent *nethtml.Node, insideSVG bool) error {
	for child := parent.FirstChild; child != nil; {
		next := child.NextSibling
		if child.Type == nethtml.ElementNode && removedHTMLElement(strings.ToLower(child.Data)) {
			parent.RemoveChild(child)
			child = next
			continue
		}
		if err := state.sanitizeNode(child, insideSVG); err != nil {
			return err
		}
		child = next
	}
	return nil
}

// inlineImage validates inline image data or fetches a remote image safely.
func (state *htmlPreparation) inlineImage(source string) (string, error) {
	lowerSource := strings.ToLower(source)
	if strings.HasPrefix(lowerSource, "data:") {
		if strings.HasPrefix(lowerSource, "data:image/svg+xml;base64,") {
			header, payload, _ := strings.Cut(source, ",")
			data, err := base64.StdEncoding.DecodeString(payload)
			if err != nil || len(data) > maxSVGImageBytes || !strings.EqualFold(header, "data:image/svg+xml;base64") {
				return "", status.Error(codes.InvalidArgument, "SVG 图片 data URI 无效")
			}
			sanitized, err := sanitizeHTMLSVG(data)
			if err != nil {
				return "", status.Error(codes.InvalidArgument, "SVG 图片无效或超过限制")
			}
			return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(sanitized), nil
		}
		data, mediaType, err := decodeRasterDataURI(source)
		if err != nil {
			if errors.Is(err, errRemoteImageTooLarge) {
				return "", status.Error(codes.ResourceExhausted, "内嵌图片超过大小限制")
			}
			return "", status.Error(codes.InvalidArgument, "仅支持有效的 PNG/JPEG 图片 data URI")
		}
		return encodeRasterDataURI(data, mediaType)
	}
	if strings.HasPrefix(lowerSource, "//") {
		return "", status.Error(codes.InvalidArgument, "图片 URL 必须包含 http 或 https 协议")
	}
	if !strings.HasPrefix(lowerSource, "http://") && !strings.HasPrefix(lowerSource, "https://") {
		return "", nil
	}
	state.remoteCount++
	if state.remoteCount > maxRemoteImages {
		return "", status.Error(codes.ResourceExhausted, "HTML 远程图片数量超过限制")
	}
	if cached, ok := state.imageDataURI[source]; ok {
		return cached, nil
	}
	data, err := state.fetcher.Fetch(state.ctx, source)
	if err != nil {
		if errors.Is(err, errUnsafeRemoteImageURL) {
			return "", status.Error(codes.InvalidArgument, "HTML 图片 URL 指向不允许的网络地址")
		}
		if errors.Is(err, errRemoteImageTooLarge) {
			return "", status.Error(codes.ResourceExhausted, "HTML 远程图片超过大小限制")
		}
		if state.ctx.Err() != nil {
			return "", status.FromContextError(state.ctx.Err()).Err()
		}
		return "", nil
	}
	if state.remoteBytes+len(data) > maxRemoteImagesBytes {
		return "", status.Error(codes.ResourceExhausted, "HTML 远程图片总大小超过限制")
	}
	state.remoteBytes += len(data)
	mediaType, err := rasterImageType(data)
	if err != nil {
		if errors.Is(err, errRemoteImageTooLarge) {
			return "", status.Error(codes.ResourceExhausted, "HTML 远程图片超过大小或像素限制")
		}
		sanitized, svgErr := sanitizeHTMLSVG(data)
		if svgErr != nil {
			return "", nil
		}
		imageData := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(sanitized)
		state.imageDataURI[source] = imageData
		return imageData, nil
	}
	imageData, err := encodeRasterDataURI(data, mediaType)
	if err != nil {
		return "", err
	}
	configuration, _, _ := image.DecodeConfig(bytes.NewReader(data))
	state.remotePixels += int64(configuration.Width) * int64(configuration.Height)
	if state.remotePixels > maxRemoteImagesPixels {
		return "", status.Error(codes.ResourceExhausted, "HTML 远程图片总像素超过限制")
	}
	state.imageDataURI[source] = imageData
	return imageData, nil
}

// Fetch downloads one image while enforcing public-address, redirect, size, and time limits.
func (publicRemoteImageFetcher) Fetch(ctx context.Context, source string) ([]byte, error) {
	target, err := parseRemoteImageURL(source)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: remoteImageTimeout}
	transport := &http.Transport{
		DialContext: func(dialContext context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, errUnsafeRemoteImageURL
			}
			addresses, err := net.DefaultResolver.LookupNetIP(dialContext, "ip", host)
			if err != nil || len(addresses) == 0 {
				return nil, err
			}
			for _, address := range addresses {
				if !isPublicRemoteImageIP(address) {
					return nil, errUnsafeRemoteImageURL
				}
			}
			var dialError error
			for _, address := range addresses {
				connection, err := dialer.DialContext(dialContext, network, net.JoinHostPort(address.String(), port))
				if err == nil {
					return connection, nil
				}
				dialError = err
			}
			return nil, dialError
		},
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
		DisableKeepAlives:     true,
	}
	client := &http.Client{
		Timeout:   remoteImageTimeout,
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return http.ErrUseLastResponse
			}
			if via[len(via)-1].URL.Scheme == "https" && request.URL.Scheme != "https" {
				return errUnsafeRemoteImageURL
			}
			_, err := parseRemoteImageURL(request.URL.String())
			return err
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errUnsafeRemoteImageURL
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote image returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxRemoteImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRemoteImageBytes {
		return nil, errRemoteImageTooLarge
	}
	return data, nil
}

// parseRemoteImageURL rejects schemes, ports, and authorities outside the public web.
func parseRemoteImageURL(source string) (*url.URL, error) {
	if len(source) > maxRemoteImageURLBytes {
		return nil, errUnsafeRemoteImageURL
	}
	target, err := url.Parse(source)
	if err != nil || target.User != nil || target.Hostname() == "" || target.Opaque != "" {
		return nil, errUnsafeRemoteImageURL
	}
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return nil, errUnsafeRemoteImageURL
	}
	switch target.Scheme {
	case "http":
		if target.Port() != "" && target.Port() != "80" {
			return nil, errUnsafeRemoteImageURL
		}
	case "https":
		if target.Port() != "" && target.Port() != "443" {
			return nil, errUnsafeRemoteImageURL
		}
	default:
		return nil, errUnsafeRemoteImageURL
	}
	if address, err := netip.ParseAddr(target.Hostname()); err == nil && !isPublicRemoteImageIP(address) {
		return nil, errUnsafeRemoteImageURL
	}
	target.Fragment = ""
	return target, nil
}

// isPublicRemoteImageIP excludes private, local, special-use, and documentation ranges.
func isPublicRemoteImageIP(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() ||
		address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() ||
		address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	for _, blocked := range blockedRemoteImageNets {
		if blocked.Contains(address) {
			return false
		}
	}
	return true
}

// decodeRasterDataURI only accepts base64-encoded PNG and JPEG images.
func decodeRasterDataURI(source string) ([]byte, string, error) {
	header, payload, found := strings.Cut(source, ",")
	if !found {
		return nil, "", errInvalidRasterImage
	}
	mediaType := ""
	switch strings.ToLower(header) {
	case "data:image/png;base64":
		mediaType = "image/png"
	case "data:image/jpeg;base64", "data:image/jpg;base64":
		mediaType = "image/jpeg"
	default:
		return nil, "", errInvalidRasterImage
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, "", errInvalidRasterImage
	}
	if len(data) > maxRemoteImageBytes {
		return nil, "", errRemoteImageTooLarge
	}
	actualType, err := rasterImageType(data)
	if err != nil || actualType != mediaType {
		return nil, "", errInvalidRasterImage
	}
	return data, actualType, nil
}

// rasterImageType validates the image format and decoded dimensions before rendering.
func rasterImageType(data []byte) (string, error) {
	if len(data) == 0 || len(data) > maxRemoteImageBytes {
		return "", errRemoteImageTooLarge
	}
	configuration, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", errInvalidRasterImage
	}
	if format != "png" && format != "jpeg" {
		return "", errInvalidRasterImage
	}
	if configuration.Width < 1 || configuration.Height < 1 ||
		configuration.Width > maxRemoteImageDimension || configuration.Height > maxRemoteImageDimension ||
		int64(configuration.Width)*int64(configuration.Height) > maxHTMLPixels {
		return "", errRemoteImageTooLarge
	}
	if format == "jpeg" {
		return "image/jpeg", nil
	}
	return "image/png", nil
}

// encodeRasterDataURI returns a normalized image URL for Ogre's in-memory decoder.
func encodeRasterDataURI(data []byte, mediaType string) (string, error) {
	if _, err := rasterImageType(data); err != nil {
		if errors.Is(err, errRemoteImageTooLarge) {
			return "", status.Error(codes.ResourceExhausted, "HTML 图片超过大小或像素限制")
		}
		return "", status.Error(codes.InvalidArgument, "HTML 图片不是有效的 PNG/JPEG")
	}
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// findHTMLNode returns the first element with the requested tag name.
func findHTMLNode(root *nethtml.Node, tag string) *nethtml.Node {
	stack := []*nethtml.Node{root}
	for len(stack) != 0 {
		last := len(stack) - 1
		current := stack[last]
		stack = stack[:last]
		if current.Type == nethtml.ElementNode && current.Data == tag {
			return current
		}
		for child := current.LastChild; child != nil; child = child.PrevSibling {
			stack = append(stack, child)
		}
	}
	return nil
}

// sanitizeInlineStyle removes external resource URLs and font families that trigger fetches.
func sanitizeInlineStyle(value string) string {
	declarations := strings.Split(value, ";")
	filtered := declarations[:0]
	for _, declaration := range declarations {
		property, _, found := strings.Cut(declaration, ":")
		if !found {
			continue
		}
		lower := strings.ToLower(declaration)
		if strings.Contains(lower, "url(") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(property), "font-family") {
			declaration = "font-family:'" + htmlFontFamily + "'"
		} else if strings.EqualFold(strings.TrimSpace(property), "font") {
			continue
		} else if isHTMLDimensionProperty(strings.TrimSpace(property)) {
			_, value, _ := strings.Cut(declaration, ":")
			if !safeDimensionValue(strings.TrimSpace(value), maxHTMLDimension) {
				continue
			}
		} else if strings.EqualFold(strings.TrimSpace(property), "font-size") {
			_, value, _ := strings.Cut(declaration, ":")
			if !safeFontSize(strings.TrimSpace(value)) {
				continue
			}
		}
		filtered = append(filtered, strings.TrimSpace(declaration))
	}
	return strings.Join(filtered, ";")
}

// countHTMLNodes bounds HTML parsing and resource preparation work before rendering.
func countHTMLNodes(root *nethtml.Node) int {
	type item struct {
		node  *nethtml.Node
		depth int
	}
	stack := []item{{node: root, depth: 1}}
	count := 0
	for len(stack) != 0 {
		last := len(stack) - 1
		current := stack[last]
		stack = stack[:last]
		count++
		if count > maxHTMLNodes || current.depth > maxHTMLDepth {
			return maxHTMLNodes + 1
		}
		for child := current.node.FirstChild; child != nil; child = child.NextSibling {
			stack = append(stack, item{node: child, depth: current.depth + 1})
		}
	}
	return count
}

// sanitizeTailwindClasses drops URL-based backgrounds and font-family overrides.
func sanitizeTailwindClasses(value string) string {
	classes := strings.Fields(value)
	filtered := classes[:0]
	for _, className := range classes {
		lower := strings.ToLower(className)
		parts := strings.Split(lower, ":")
		utility := parts[len(parts)-1]
		if strings.Contains(lower, "url(") || lower == "font-sans" || lower == "font-serif" || lower == "font-mono" ||
			strings.HasPrefix(utility, "font-[") || strings.HasPrefix(utility, "font-(") ||
			strings.HasPrefix(utility, "w-(") || strings.HasPrefix(utility, "h-(") ||
			strings.HasPrefix(utility, "min-w-(") || strings.HasPrefix(utility, "max-w-(") ||
			strings.HasPrefix(utility, "min-h-(") || strings.HasPrefix(utility, "max-h-(") ||
			strings.HasPrefix(utility, "size-(") || strings.HasPrefix(utility, "basis-(") ||
			strings.HasPrefix(utility, "text-(") || strings.HasPrefix(utility, "[") {
			continue
		}
		if !safeTailwindArbitraryDimension(utility) {
			continue
		}
		if strings.HasPrefix(utility, "text-[") && !safeTailwindArbitraryTextSize(utility) {
			continue
		}
		filtered = append(filtered, className)
		if len(filtered) == maxHTMLClasses {
			break
		}
	}
	return strings.Join(filtered, " ")
}

// safeTailwindArbitraryDimension bounds utility values Ogre uses for layout.
func safeTailwindArbitraryDimension(className string) bool {
	match := tailwindArbitraryDimension.FindStringSubmatch(className)
	if len(match) != 2 {
		return !strings.HasPrefix(className, "w-[") && !strings.HasPrefix(className, "h-[") &&
			!strings.HasPrefix(className, "min-w-[") && !strings.HasPrefix(className, "max-w-[") &&
			!strings.HasPrefix(className, "min-h-[") && !strings.HasPrefix(className, "max-h-[") &&
			!strings.HasPrefix(className, "size-[") && !strings.HasPrefix(className, "basis-[")
	}
	return safeDimensionValue(match[1], maxHTMLDimension)
}

// isHTMLDimensionProperty identifies declarations that can affect image allocation size.
func isHTMLDimensionProperty(property string) bool {
	switch strings.ToLower(property) {
	case "width", "height", "min-width", "max-width", "min-height", "max-height", "flex-basis":
		return true
	default:
		return false
	}
}

// safeDimensionValue allows bounded absolute sizes and non-expanding percentages.
func safeDimensionValue(value string, maximum float64) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "auto", "none", "min-content", "max-content", "fit-content":
		return true
	}
	unit := ""
	for _, candidate := range []string{"px", "%", "vw", "vh", "rem", "em"} {
		if strings.HasSuffix(value, candidate) {
			unit = candidate
			value = strings.TrimSpace(strings.TrimSuffix(value, candidate))
			break
		}
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(number) || number < 0 || number > maximum {
		return false
	}
	if unit == "%" || unit == "vw" || unit == "vh" {
		return number <= 100
	}
	if unit == "em" || unit == "rem" {
		return number <= maximum/256
	}
	return true
}

// safeFontSize avoids recursive relative font growth and bounds font allocations.
func safeFontSize(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.HasSuffix(value, "em") && !strings.HasSuffix(value, "rem") || strings.HasSuffix(value, "%") {
		return false
	}
	return safeDimensionValue(value, 256)
}

// safeTailwindArbitraryTextSize bounds arbitrary font sizes without stripping text colors.
func safeTailwindArbitraryTextSize(className string) bool {
	value := strings.TrimSuffix(strings.TrimPrefix(className, "text-["), "]")
	if strings.HasPrefix(value, "#") || strings.HasPrefix(value, "--") || strings.Contains(value, ":") {
		return true
	}
	return safeFontSize(value)
}

// removedHTMLElement lists content Ogre cannot execute or safely fetch as a resource.
func removedHTMLElement(tag string) bool {
	switch tag {
	case "style", "script", "link", "iframe", "object", "embed", "video", "audio", "source", "track",
		"foreignobject", "animate", "animatemotion", "animatetransform", "set", "discard":
		return true
	default:
		return false
	}
}
