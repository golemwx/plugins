package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	idraw "image/draw"
	_ "image/jpeg"
	"image/png"
	"strings"
	"unicode"

	textfont "github.com/go-text/typesetting/font"
	"github.com/golemwx/sdk/capability"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// canvasPadding 是画布内容的四周留白
	canvasPadding = 32
	// maxCanvasHeight 是允许的最大输出画布高度
	maxCanvasHeight = 8192
	// maxCanvasPixels 是允许的最大输出像素总数
	maxCanvasPixels = 16 << 20
)

// span 是同一字体和装饰的一段连续内容
type span struct {
	text  string    // UTF-8 内容
	style spanStyle // 字形和装饰样式
}

// spanStyle 控制 Markdown 行内绘制
type spanStyle struct {
	role   fontRole // 字体槽位
	link   bool     // 链接下划线
	code   bool     // 行内代码底色
	strike bool     // 删除线
}

// glyph 是布局后可直接绘制的一个 Unicode 字形
type glyph struct {
	char   rune        // 当前字符
	face   font.Face   // 轮廓字体面
	bitmap image.Image // 彩色 emoji 位图
	width  int         // 字符占用宽度
}

// styledGlyph 将绘制样式与缓存字形分开
type styledGlyph struct {
	glyph glyph     // 字形和宽度
	style spanStyle // 行内绘制装饰
}

// textLine 保存已完成换行的字符和行宽
type textLine struct {
	glyphs []styledGlyph // 本行字形
	width  int           // 本行宽度
}

// faceKey 确定某字号的字体面
type faceKey struct {
	role fontRole // 字体槽位
	size int      // 像素字号
}

// glyphKey 确定当前请求中可复用的字形
type glyphKey struct {
	faceKey      // 字体槽位和字号
	char    rune // Unicode 码点
}

// openedFont 使用单次渲染独占的字体面，避免共享可变缓存
type openedFont struct {
	outline *opentype.Font // 用于查找轮廓字形
	face    font.Face      // 用于绘制轮廓字形
	bitmap  *textfont.Face // 用于读取彩色位图
}

// renderPage 构建先布局、后绘制的单张图片
type renderPage struct {
	ctx       context.Context          // 当前能力请求的取消信号
	fonts     *fontLibrary             // 共享的只读字体数据
	faces     map[faceKey][]openedFont // 当前渲染使用的字体面
	glyphs    map[glyphKey]glyph       // 当前渲染解析过的字形
	paint     []func(*image.RGBA)      // 按顺序绘制已布局内容
	width     int                      // 画布宽度
	height    int                      // 已布局内容底部
	limit     int                      // 扣除底部留白后的画布最大高度
	fg        color.RGBA               // 正文颜色
	bg        color.RGBA               // 画布背景颜色
	autoWidth bool                     // 是否按内容收窄画布
}

// renderImage 共用文本和 Markdown 的字体、尺寸限制及 PNG 编码
func renderImage(ctx context.Context, fonts *fontLibrary, request imageRequest, markdown bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	page := &renderPage{
		ctx: ctx, fonts: fonts, width: request.Width, height: canvasPadding,
		limit: min(maxCanvasHeight, maxCanvasPixels/request.Width) - canvasPadding,
		fg:    parseColor(request.FontColor), bg: parseColor(request.BGColor),
		autoWidth: request.AutoWidth,
		faces:     make(map[faceKey][]openedFont), glyphs: make(map[glyphKey]glyph),
	}
	defer page.close()

	box := textBox{left: canvasPadding, width: request.Width - 2*canvasPadding}
	var err error
	if markdown {
		err = page.layoutMarkdown(request.Content, box, request.FontSize)
	} else {
		err = page.addText([]span{{text: request.Content}}, box, request.FontSize)
	}
	if err != nil {
		return nil, err
	}
	return page.encode()
}

// close 释放本次渲染创建的所有轮廓字体面
func (page *renderPage) close() {
	for _, faces := range page.faces {
		for _, face := range faces {
			if face.face != nil {
				_ = face.face.Close()
			}
		}
	}
}

// openFaces 按自定义、内嵌的顺序创建各字号的字体面
func (page *renderPage) openFaces(key faceKey) []openedFont {
	if faces, ok := page.faces[key]; ok {
		return faces
	}
	sources := page.fonts.load[key.role]()
	var faces []openedFont
	for _, parsed := range [...]parsedFont{sources.custom, sources.builtin} {
		var opened openedFont
		if parsed.outline != nil {
			opened.outline = parsed.outline
			opened.face, _ = opentype.NewFace(parsed.outline, &opentype.FaceOptions{Size: float64(key.size), DPI: 72})
		}
		if parsed.bitmap != nil {
			opened.bitmap = textfont.NewFace(parsed.bitmap)
			opened.bitmap.SetPpem(uint16(key.size), uint16(key.size))
		}
		if opened.face != nil || opened.bitmap != nil {
			faces = append(faces, opened)
		}
	}
	page.faces[key] = faces
	return faces
}

// resolveGlyph 优先使用 emoji 槽位，然后按指定样式和正文槽位查找字形
func (page *renderPage) resolveGlyph(key glyphKey) (glyph, error) {
	if resolved, ok := page.glyphs[key]; ok {
		return resolved, nil
	}
	roles := []fontRole{key.role}
	if key.role != regularFont {
		roles = append(roles, regularFont)
	}
	if isEmojiRune(key.char) {
		roles = append([]fontRole{emojiFont}, roles...)
	}
	if unicode.Is(unicode.Hangul, key.char) {
		roles = append(roles, hangulFallback)
	}
	for _, role := range roles {
		for _, face := range page.openFaces(faceKey{role: role, size: key.size}) {
			if resolved, ok := face.resolve(key.char, key.size); ok {
				page.glyphs[key] = resolved
				return resolved, nil
			}
		}
	}
	return glyph{}, status.Errorf(codes.FailedPrecondition, "字体缺少字形 U+%04X", key.char)
}

// resolve 在同一字体中优先读取彩色位图，否则使用轮廓字形
func (opened openedFont) resolve(character rune, size int) (glyph, bool) {
	if opened.bitmap != nil {
		if id, ok := opened.bitmap.NominalGlyph(character); ok {
			if bitmap, ok := opened.bitmap.GlyphDataBitmap(uint16(id)); ok {
				if decoded := decodeGlyphBitmap(bitmap); decoded != nil {
					bounds := decoded.Bounds()
					width := max(1, bounds.Dx()*size/bounds.Dy())
					return glyph{char: character, bitmap: decoded, width: width}, true
				}
			}
		}
	}
	if opened.face == nil {
		return glyph{}, false
	}
	var buffer sfnt.Buffer
	id, err := opened.outline.GlyphIndex(&buffer, character)
	if err != nil || id == 0 {
		return glyph{}, false
	}
	// 位图字体可能有 cmap 和 advance，但没有可绘制的轮廓
	bounds, advance, ok := opened.face.GlyphBounds(character)
	if !ok || bounds.Empty() && !unicode.IsSpace(character) {
		return glyph{}, false
	}
	return glyph{char: character, face: opened.face, width: max(1, advance.Ceil())}, true
}

// decodeGlyphBitmap 只解码可安全容纳在小型位图内的 emoji 图像
func decodeGlyphBitmap(bitmap textfont.GlyphBitmap) image.Image {
	if bitmap.Format != textfont.PNG && bitmap.Format != textfont.JPG || len(bitmap.Data) == 0 {
		return nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(bitmap.Data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 512 || config.Height > 512 {
		return nil
	}
	decoded, _, _ := image.Decode(bytes.NewReader(bitmap.Data))
	return decoded
}

// textBox 定义行的横向绘制范围
type textBox struct {
	left  int // 左侧起点
	width int // 可用宽度
}

// inset 缩小排版范围并保留左右留白
func (box textBox) inset(left, right int) textBox {
	return textBox{left: box.left + left, width: box.width - left - right}
}

// lineHeight 为下降字形留出额外行高
func lineHeight(size int) int {
	return size + size/3
}

// layoutText 逐字形测量并换行，同时限制未绘制内容的大小
func (page *renderPage) layoutText(spans []span, box textBox, size int) ([]textLine, error) {
	maxLines := (page.limit - page.height) / lineHeight(size)
	if maxLines < 1 || box.width < size {
		return nil, canvasLimitError()
	}
	lines := []textLine{{}}
	for _, run := range spans {
		value := strings.ReplaceAll(strings.ReplaceAll(run.text, "\r\n", "\n"), "\r", "\n")
		value = strings.ReplaceAll(value, "\t", "    ")
		for _, character := range value {
			if err := page.ctx.Err(); err != nil {
				return nil, err
			}
			if character == '\n' {
				lines = append(lines, textLine{})
			} else if !unicode.IsControl(character) && !isZeroWidth(character) {
				resolved, err := page.resolveGlyph(glyphKey{faceKey: faceKey{role: run.style.role, size: size}, char: character})
				if err != nil {
					return nil, err
				}
				line := &lines[len(lines)-1]
				if line.width+resolved.width > box.width && len(line.glyphs) > 0 {
					lines = append(lines, textLine{})
					line = &lines[len(lines)-1]
				}
				line.glyphs = append(line.glyphs, styledGlyph{glyph: resolved, style: run.style})
				line.width += resolved.width
			}
			if len(lines) > maxLines {
				return nil, canvasLimitError()
			}
		}
	}
	return lines, nil
}

// addText 布局文本块并推进文档当前位置
func (page *renderPage) addText(spans []span, box textBox, size int) error {
	lines, err := page.layoutText(spans, box, size)
	if err != nil {
		return err
	}
	page.addLines(lines, box, page.height, size)
	return page.advance(len(lines) * lineHeight(size))
}

// advance 在不超过画布上限的前提下推进纵向布局
func (page *renderPage) advance(pixels int) error {
	if pixels > page.limit-page.height {
		return canvasLimitError()
	}
	page.height += pixels
	return nil
}

// canvasLimitError 统一报告画布空间不足
func canvasLimitError() error {
	return status.Error(codes.ResourceExhausted, "内容超过图片画布限制")
}

// addLines 记录一组文本行，待画布高度确定后再绘制
func (page *renderPage) addLines(lines []textLine, box textBox, top, size int) {
	page.paint = append(page.paint, func(canvas *image.RGBA) {
		clipped := canvas.SubImage(image.Rect(box.left, 0, box.left+box.width, canvas.Bounds().Max.Y)).(*image.RGBA)
		for index, line := range lines {
			page.drawLine(clipped, line, box.left, top+index*lineHeight(size)+size, size)
		}
	})
}

// addRect 在图片上添加边框或背景等装饰
func (page *renderPage) addRect(rect image.Rectangle, fill color.Color) {
	page.paint = append(page.paint, func(canvas *image.RGBA) {
		idraw.Draw(canvas, rect, image.NewUniform(fill), image.Point{}, idraw.Src)
	})
}

// muted 将前景色混入背景色，使 Markdown 装饰随用户颜色调整
func (page *renderPage) muted(weight int) color.RGBA {
	return color.RGBA{
		R: uint8((int(page.fg.R)*weight + int(page.bg.R)*(100-weight)) / 100),
		G: uint8((int(page.fg.G)*weight + int(page.bg.G)*(100-weight)) / 100),
		B: uint8((int(page.fg.B)*weight + int(page.bg.B)*(100-weight)) / 100), A: 255,
	}
}

// drawLine 绘制字形和行内 Markdown 装饰
func (page *renderPage) drawLine(canvas *image.RGBA, line textLine, cursor, baseline, size int) {
	ink := image.NewUniform(page.fg)
	codeFill := image.NewUniform(page.muted(8))
	start := cursor
	for _, item := range line.glyphs {
		if item.style.code {
			resolved := item.glyph
			idraw.Draw(canvas, image.Rect(cursor, baseline-size, cursor+resolved.width, baseline+size/5), codeFill, image.Point{}, idraw.Src)
		}
		cursor += item.glyph.width
	}
	cursor = start
	for _, item := range line.glyphs {
		resolved, style := item.glyph, item.style
		if resolved.bitmap != nil {
			target := image.Rect(cursor, baseline-size, cursor+resolved.width, baseline)
			xdraw.CatmullRom.Scale(canvas, target, resolved.bitmap, resolved.bitmap.Bounds(), idraw.Over, nil)
		} else {
			drawer := font.Drawer{Dst: canvas, Src: ink, Face: resolved.face, Dot: fixed.P(cursor, baseline)}
			drawer.DrawString(string(resolved.char))
		}
		if style.link {
			idraw.Draw(canvas, image.Rect(cursor, baseline+2, cursor+resolved.width, baseline+2+max(1, size/18)), ink, image.Point{}, idraw.Src)
		}
		if style.strike {
			idraw.Draw(canvas, image.Rect(cursor, baseline-size/3, cursor+resolved.width, baseline-size/3+max(1, size/18)), ink, image.Point{}, idraw.Src)
		}
		cursor += resolved.width
	}
}

// encode 绘制最终画布并校验 PNG 载荷上限
func (page *renderPage) encode() ([]byte, error) {
	if err := page.ctx.Err(); err != nil {
		return nil, err
	}
	canvas := image.NewRGBA(image.Rect(0, 0, page.width, page.height+canvasPadding))
	idraw.Draw(canvas, canvas.Bounds(), image.NewUniform(page.bg), image.Point{}, idraw.Src)
	for _, paint := range page.paint {
		if err := page.ctx.Err(); err != nil {
			return nil, err
		}
		paint(canvas)
	}
	if page.autoWidth {
		canvas = page.trimWidth(canvas)
	}
	var output bytes.Buffer
	if err := png.Encode(&output, canvas); err != nil {
		return nil, status.Error(codes.Internal, "PNG 图片编码失败")
	}
	if output.Len() > capability.MaxPayloadBytes {
		return nil, status.Error(codes.ResourceExhausted, "PNG 图片超过 SDK 能力载荷上限")
	}
	return output.Bytes(), nil
}

// trimWidth 保留文字和装饰并裁掉多余的右侧背景留白
func (page *renderPage) trimWidth(canvas *image.RGBA) *image.RGBA {
	maxX := -1
	for y := canvas.Bounds().Min.Y; y < canvas.Bounds().Max.Y; y++ {
		for x := canvas.Bounds().Max.X - 1; x > maxX; x-- {
			if canvas.RGBAAt(x, y) != page.bg {
				maxX = x
				break
			}
		}
	}
	trimmedWidth := max(128, min(page.width, maxX+1+canvasPadding))
	return canvas.SubImage(image.Rect(0, 0, trimmedWidth, canvas.Bounds().Max.Y)).(*image.RGBA)
}

// isEmojiRune 判断哪些码点优先查询 emoji 字体
func isEmojiRune(character rune) bool {
	return character >= 0x1F000 && character <= 0x1FAFF ||
		character >= 0x2600 && character <= 0x27FF || character >= 0x2300 && character <= 0x23FF
}

// isZeroWidth 过滤当前逐码点排版无法单独绘制的格式控制字符
func isZeroWidth(character rune) bool {
	return character == 0xFE0E || character == 0xFE0F || unicode.Is(unicode.Cf, character)
}
