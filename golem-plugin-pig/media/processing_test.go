package media

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	messagetype "github.com/golemwx/sdk/types/message"
)

func TestExtractTextByFormat(t *testing.T) {
	plain, err := ExtractText(Reference{Kind: "file", Name: "notes.txt"}, []byte("hello"))
	if err != nil || plain != "hello" {
		t.Fatalf("ExtractText(plain) = (%q, %v), want hello", plain, err)
	}
	if _, err := ExtractText(Reference{Kind: "file", Name: "notes.pdf"}, []byte("%PDF")); err == nil {
		t.Fatal("ExtractText() accepted a PDF while PDF extraction is unsupported")
	}
}

func TestExtractOfficeText(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	file, err := writer.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(`<document><p>hello</p><p>world</p></document>`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := ExtractOfficeText(archive.Bytes(), ".docx")
	if err != nil || got != "hello world" {
		t.Fatalf("ExtractOfficeText() = (%q, %v), want hello world", got, err)
	}
}

func TestValidateIncomingEmojiURLDoesNotRequireAESKey(t *testing.T) {
	reference := Reference{Kind: "emoji", Media: &messagetype.Media{FileID: "https://cdn.example/sticker", Size: 0}}
	if err := ValidateIncomingMedia(reference, DefaultMaxBytes, true); err != nil {
		t.Fatalf("ValidateIncomingMedia() error = %v", err)
	}
	if err := ValidateIncomingMedia(reference, DefaultMaxBytes, false); err == nil || !strings.Contains(err.Error(), "元数据") {
		t.Fatalf("ValidateIncomingMedia() without direct URL = %v, want incomplete metadata", err)
	}
}
