package media

import (
	"bytes"
	"testing"

	messagetype "github.com/golemwx/sdk/types/message"
)

// TestValidateIncomingMedia 验证 CDN 元数据和下载大小上限
func TestValidateIncomingMedia(t *testing.T) {
	tests := []struct {
		name      string
		reference Reference
		maxBytes  int64
		wantErr   bool
	}{
		{name: "within limit", reference: Reference{Media: &messagetype.Media{FileID: "file-1", AesKey: "key", Size: 10}}, maxBytes: 10},
		{name: "image size unknown", reference: Reference{Kind: "image", Media: &messagetype.Media{FileID: "image-id", AesKey: "key"}}, maxBytes: 10},
		{name: "file size unknown", reference: Reference{Kind: "file", Media: &messagetype.Media{FileID: "file-id", AesKey: "key"}}, maxBytes: 10, wantErr: true},
		{name: "negative image size", reference: Reference{Kind: "image", Media: &messagetype.Media{FileID: "image-id", AesKey: "key", Size: -1}}, maxBytes: 10, wantErr: true},
		{name: "exceeds limit", reference: Reference{Media: &messagetype.Media{FileID: "file-1", AesKey: "key", Size: 11}}, maxBytes: 10, wantErr: true},
		{name: "missing file id", reference: Reference{Media: &messagetype.Media{Size: 10}}, maxBytes: 10, wantErr: true},
		{name: "missing aes key", reference: Reference{Media: &messagetype.Media{FileID: "file-1", Size: 10}}, maxBytes: 10, wantErr: true},
		{name: "unknown size", reference: Reference{Media: &messagetype.Media{FileID: "file-1", AesKey: "key"}}, maxBytes: 10, wantErr: true},
		{name: "invalid limit", reference: Reference{Media: &messagetype.Media{FileID: "file-1", AesKey: "key", Size: 1}}, maxBytes: 0, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateIncomingMedia(test.reference, test.maxBytes, false)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateIncomingMedia() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

// TestImageMIMETypeFromData 验证优先使用内容判断图片类型
func TestImageMIMETypeFromData(t *testing.T) {
	tests := []struct {
		name   string
		format string
		data   []byte
		want   string
	}{
		{name: "detect jpeg without media format", data: []byte{0xff, 0xd8, 0xff, 0xe0}, want: "image/jpeg"},
		{name: "detect gif without media format", data: []byte("GIF89a"), want: "image/gif"},
		{name: "detect webp without media format", data: []byte("RIFF0000WEBP"), want: "image/webp"},
		{name: "use metadata format as fallback", format: "webp", data: []byte("unknown"), want: "image/webp"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ImageMIMETypeFromData(test.format, test.data); got != test.want {
				t.Fatalf("imageMIMETypeFromData() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestExtractMediaText 验证文本、PDF 限制和超长内容防护
func TestExtractMediaText(t *testing.T) {
	tests := []struct {
		name      string
		reference Reference
		data      []byte
		want      string
		wantErr   bool
	}{
		{name: "plain text", reference: Reference{Kind: "file", Name: "notes.txt"}, data: []byte("hello"), want: "hello"},
		{name: "pdf unsupported", reference: Reference{Kind: "file", Name: "notes.pdf"}, data: []byte("%PDF"), wantErr: true},
		{name: "oversized text", reference: Reference{Kind: "file", Name: "notes.txt"}, data: bytes.Repeat([]byte("a"), MaxExtractedTextBytes+1), wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ExtractText(test.reference, test.data)
			if (err != nil) != test.wantErr {
				t.Fatalf("extractMediaText() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("extractMediaText() = %q, want %q", got, test.want)
			}
		})
	}
}
