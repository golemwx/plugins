package media

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

type emojiRoundTripper func(*http.Request) (*http.Response, error)

// RoundTrip 执行测试中的表情 HTTP 请求
func (roundTripper emojiRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTripper(request)
}

// TestDownloadEmojiURLRejectsOversizedBody 验证直连表情下载仍遵守媒体大小上限
func TestDownloadEmojiURLRejectsOversizedBody(t *testing.T) {
	client := &http.Client{Transport: emojiRoundTripper(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("12345")),
			Request:    request,
		}, nil
	})}
	_, err := DownloadEmojiURL(context.Background(), "https://emoji.example/file", 4, client)
	if err == nil || !strings.Contains(err.Error(), "超过 4 字节限制") {
		t.Fatalf("downloadEmojiURL() error = %v, want size limit error", err)
	}
}

// TestValidateEmojiCDNURL 验证只接受 HTTP(S) 默认端口的绝对 URL
func TestValidateEmojiCDNURL(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "https", value: "https://emoji.example/file?a=1&b=2"},
		{name: "http", value: "http://emoji.example/file"},
		{name: "non-http scheme", value: "file:///tmp/emoji.gif", wantErr: true},
		{name: "custom port", value: "https://emoji.example:8443/file", wantErr: true},
		{name: "userinfo", value: "https://user@emoji.example/file", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsedURL, err := url.Parse(test.value)
			if err != nil {
				t.Fatalf("url.Parse() error = %v", err)
			}
			err = validateEmojiCDNURL(parsedURL)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateEmojiCDNURL() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

// TestIsPublicEmojiCDNIP 验证阻止私有和本地地址访问
func TestIsPublicEmojiCDNIP(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "public ipv4", value: "8.8.8.8", want: true},
		{name: "public ipv6", value: "2606:4700:4700::1111", want: true},
		{name: "private ipv4", value: "10.0.0.1"},
		{name: "loopback", value: "127.0.0.1"},
		{name: "link local", value: "169.254.169.254"},
		{name: "carrier grade nat", value: "100.64.0.1"},
		{name: "unique local ipv6", value: "fd00::1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			address := netip.MustParseAddr(test.value)
			if got := isPublicEmojiCDNIP(address); got != test.want {
				t.Fatalf("isPublicEmojiCDNIP(%s) = %t, want %t", address, got, test.want)
			}
		})
	}
}
