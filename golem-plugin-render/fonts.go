package main

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	textfont "github.com/go-text/typesetting/font"
	"golang.org/x/image/font/opentype"
)

// fontRole 对应独立覆盖和加载的字体槽位
type fontRole uint8

const (
	// regularFont 用于普通文字，也是样式字体的回退
	regularFont fontRole = iota
	// boldFont 用于标题和粗体
	boldFont
	// italicFont 用于斜体
	italicFont
	// emojiFont 用于彩色或轮廓 emoji
	emojiFont
	// hangulFallback 只补充四个主字体缺失的谚文字形
	hangulFallback
	// fontRoleCount 是字体槽位数量
	fontRoleCount
	// maxFontFileBytes 限制单个自定义字体文件的读取大小
	maxFontFileBytes = 128 << 20
)

//go:embed data/MapleMono-NF-CN-Regular.ttf
var embeddedRegular []byte

//go:embed data/MapleMono-NF-CN-Bold.ttf
var embeddedBold []byte

//go:embed data/MapleMono-NF-CN-Italic.ttf
var embeddedItalic []byte

//go:embed data/NotoColorEmoji.ttf
var embeddedEmoji []byte

//go:embed data/fallback/GowunDodum-Regular.ttf
var embeddedHangul []byte

// fontLibrary 按需缓存解析结果，字体面由各次渲染独立创建
type fontLibrary struct {
	load [fontRoleCount]func() fontSources // 各槽位并发安全的惰性加载函数
}

// fontSources 将自定义字体与内嵌兜底字体分开，避免错误的回退顺序
type fontSources struct {
	custom  parsedFont // 用户指定的字体
	builtin parsedFont // 与槽位对应的内嵌字体
}

// parsedFont 保存可共享的字体数据，不包含可变的字体面缓存
type parsedFont struct {
	outline *opentype.Font // 轮廓字形数据
	bitmap  *textfont.Font // 彩色位图字形数据，仅用于 emoji
}

// newFontLibrary 注册各槽位的文件名和内嵌资源
func newFontLibrary(directory string) *fontLibrary {
	library := &fontLibrary{}
	files := [fontRoleCount]string{"regular.ttf", "bold.ttf", "italic.ttf", "emoji.ttf"}
	resources := [fontRoleCount][]byte{embeddedRegular, embeddedBold, embeddedItalic, embeddedEmoji, embeddedHangul}
	for role, filename := range files {
		library.load[role] = sync.OnceValue(func() fontSources {
			return loadFontSources(directory, filename, resources[role], fontRole(role) == emojiFont)
		})
	}
	return library
}

// loadFontSources 独立加载每种样式；无效自定义文件不会阻止内嵌字体使用
func loadFontSources(directory, filename string, embedded []byte, emoji bool) fontSources {
	var sources fontSources
	if directory != "" && filename != "" {
		data, err := readFontFile(filepath.Join(directory, filename))
		if err == nil && len(data) != 0 {
			sources.custom, err = parseFont(data, emoji)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("无法加载自定义字体，使用内嵌字体", "font", filename, "error", err)
		}
	}
	var err error
	sources.builtin, err = parseFont(embedded, emoji)
	if err != nil {
		slog.Error("无法加载内嵌字体", "font", filename, "error", err)
	}
	return sources
}

// readFontFile 仅从指定目录读取有限大小的普通文件
func readFontFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFontFileBytes {
		return nil, errors.New("字体不是普通文件或超过大小限制")
	}
	if info.Size() == 0 {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFontFileBytes+1))
	if len(data) > maxFontFileBytes {
		return nil, errors.New("字体超过大小限制")
	}
	return data, err
}

// parseFont 解析轮廓，emoji 槽位额外尝试解析彩色位图
func parseFont(data []byte, emoji bool) (parsedFont, error) {
	outline, outlineErr := opentype.Parse(data)
	parsed := parsedFont{outline: outline}
	if emoji {
		face, err := textfont.ParseTTF(bytes.NewReader(data))
		if err == nil {
			parsed.bitmap = face.Font
		}
	}
	if parsed.outline == nil && parsed.bitmap == nil {
		return parsedFont{}, fmt.Errorf("无法解析 TTF 字体: %w", outlineErr)
	}
	return parsed, nil
}
