package media

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	messagetype "github.com/golemwx/sdk/types/message"
)

const (
	DefaultMaxBytes        = 10 * 1024 * 1024
	MaxOfficeExpandedBytes = 40 * 1024 * 1024
	MaxExtractedTextBytes  = 256 * 1024
)

// Reference 描述一条消息中的媒体引用。
type Reference struct {
	ID     string
	Kind   string
	Name   string
	Media  *messagetype.Media
	Format string
}

// ValidateIncomingMedia 检查媒体引用的 CDN 字段和声明大小。
func ValidateIncomingMedia(reference Reference, maxBytes int64, directEmojiURL bool) error {
	if reference.Media == nil || strings.TrimSpace(reference.Media.GetFileID()) == "" {
		return errors.New("附件 CDN 元数据不完整")
	}
	if !directEmojiURL && strings.TrimSpace(reference.Media.GetAesKey()) == "" {
		return errors.New("附件 CDN 元数据不完整")
	}
	size := reference.Media.GetSize()
	if size < 0 || size == 0 && reference.Kind != "image" && reference.Kind != "emoji" {
		return errors.New("附件 CDN 元数据不完整")
	}
	if maxBytes <= 0 || size > maxBytes {
		return fmt.Errorf("附件大小超出限制（%d 字节）", maxBytes)
	}
	return nil
}

// ExtractText 提取受支持的文本、Office 或 PDF 文件内容。
func ExtractText(reference Reference, data []byte) (string, error) {
	extension := strings.ToLower(filepath.Ext(reference.Name))
	if extension == ".docx" || extension == ".xlsx" || extension == ".pptx" {
		return ExtractOfficeText(data, extension)
	}
	if extension == ".pdf" || strings.Contains(strings.ToLower(reference.Format), "pdf") {
		return "", errors.New("暂不支持 PDF 文本提取；可配置受信任的 MCP 文档解析工具")
	}
	if !utf8.Valid(data) || bytes.IndexFunc(data, func(value rune) bool {
		return value < 0x20 && value != '\n' && value != '\r' && value != '\t'
	}) >= 0 {
		return "", errors.New("当前仅支持读取 UTF-8 文本和 DOCX/XLSX/PPTX 文件")
	}
	if len(data) == 0 {
		return "(空文件)", nil
	}
	if len(data) > MaxExtractedTextBytes {
		return "", fmt.Errorf("文本文件内容超过 %d 字节限制", MaxExtractedTextBytes)
	}
	return string(data), nil
}

// ExtractOfficeText 从 Office ZIP XML 文件提取文本。
func ExtractOfficeText(data []byte, extension string) (string, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", errors.New("Office 文件不是有效的 ZIP 文档")
	}
	var total uint64
	var result strings.Builder
	for _, file := range archive.File {
		name := strings.ToLower(file.Name)
		selected := false
		switch extension {
		case ".docx":
			selected = name == "word/document.xml"
		case ".xlsx":
			selected = name == "xl/sharedstrings.xml" || strings.HasPrefix(name, "xl/worksheets/sheet") && strings.HasSuffix(name, ".xml")
		case ".pptx":
			selected = strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml")
		}
		if !selected {
			continue
		}
		total += file.UncompressedSize64
		if total > MaxOfficeExpandedBytes || file.UncompressedSize64 > MaxOfficeExpandedBytes {
			return "", errors.New("Office 文档解压内容超过 40 MiB 限制")
		}
		reader, err := file.Open()
		if err != nil {
			return "", err
		}
		content, readErr := io.ReadAll(io.LimitReader(reader, MaxOfficeExpandedBytes+1))
		closeErr := reader.Close()
		if readErr != nil {
			return "", readErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		if len(content) > MaxOfficeExpandedBytes {
			return "", errors.New("Office XML 内容超出限制")
		}
		decoder := xml.NewDecoder(bytes.NewReader(content))
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", errors.New("Office XML 内容无效")
			}
			if text, ok := token.(xml.CharData); ok {
				value := strings.TrimSpace(string(text))
				if value != "" {
					if result.Len() > 0 {
						result.WriteByte(' ')
					}
					result.WriteString(value)
					if result.Len() > MaxExtractedTextBytes {
						return "", fmt.Errorf("Office 文档提取文本超过 %d 字节限制", MaxExtractedTextBytes)
					}
				}
			}
		}
	}
	if result.Len() == 0 {
		return "", errors.New("Office 文档中未找到可提取文本")
	}
	return result.String(), nil
}

// ImageMIMEType 将消息格式映射为图片 MIME 类型。
func ImageMIMEType(format string) string {
	value := strings.TrimSpace(strings.ToLower(format))
	if parsed, _, err := mime.ParseMediaType(value); err == nil && strings.HasPrefix(parsed, "image/") {
		return parsed
	}
	switch strings.TrimPrefix(value, ".") {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "bmp":
		return "image/bmp"
	default:
		return "image/png"
	}
}

// ImageMIMETypeFromData 优先使用下载内容探测图片格式。
func ImageMIMETypeFromData(format string, data []byte) string {
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	if detected, _, err := mime.ParseMediaType(http.DetectContentType(data)); err == nil && strings.HasPrefix(detected, "image/") {
		return detected
	}
	return ImageMIMEType(format)
}
