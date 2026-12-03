package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var emojiCDNClient = newEmojiCDNClient()

var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

// newEmojiCDNClient 创建限制目标地址和重定向的表情下载客户端
func newEmojiCDNClient() *http.Client {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			return dialEmojiCDN(ctx, address)
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(request *http.Request, previous []*http.Request) error {
			if len(previous) >= 4 || validateEmojiCDNURL(request.URL) != nil {
				return errors.New("表情 CDN 重定向目标无效")
			}
			if len(previous) > 0 && strings.EqualFold(previous[len(previous)-1].URL.Scheme, "https") &&
				!strings.EqualFold(request.URL.Scheme, "https") {
				return errors.New("表情 CDN 不允许降级到 HTTP")
			}
			return nil
		},
	}
}

// IsEmojiCDNURL 判断表情媒体标识是否为可直接请求的 HTTP URL
func IsEmojiCDNURL(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(strings.ToLower(value), "http://") || strings.HasPrefix(strings.ToLower(value), "https://")
}

// DownloadEmojiURL 按表情消息中的 CDN URL 下载受限大小的文件
func DownloadEmojiURL(ctx context.Context, rawURL string, maxBytes int64, client *http.Client) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, errors.New("表情下载大小限制无效")
	}
	parsedURL, err := url.ParseRequestURI(strings.TrimSpace(rawURL))
	if err != nil || validateEmojiCDNURL(parsedURL) != nil {
		return nil, errors.New("表情 CDN URL 无效")
	}
	parsedURL.Scheme = strings.ToLower(parsedURL.Scheme)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, errors.New("创建表情 CDN 请求失败")
	}
	if client == nil {
		client = emojiCDNClient
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New("请求表情 CDN 失败")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("表情 CDN 返回 HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return nil, errors.New("读取表情文件失败")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("表情文件超过 %d 字节限制", maxBytes)
	}
	return data, nil
}

// validateEmojiCDNURL 只允许 HTTP(S) 默认端口的绝对地址
func validateEmojiCDNURL(parsedURL *url.URL) error {
	if parsedURL == nil || parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.Fragment != "" {
		return errors.New("表情 CDN URL 缺少有效主机")
	}
	defaultPort := ""
	switch strings.ToLower(parsedURL.Scheme) {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	default:
		return errors.New("表情 CDN URL 协议无效")
	}
	if port := parsedURL.Port(); port != "" && port != defaultPort {
		return errors.New("表情 CDN URL 端口无效")
	}
	return nil
}

// dialEmojiCDN 只连接解析到公网单播地址的 CDN 主机
func dialEmojiCDN(ctx context.Context, address string) (net.Conn, error) {
	hostname, port, err := net.SplitHostPort(address)
	if err != nil || port != "80" && port != "443" {
		return nil, errors.New("表情 CDN 目标地址无效")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, hostname)
	if err != nil {
		return nil, errors.New("解析表情 CDN 主机失败")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	for _, candidate := range addresses {
		address, ok := netip.AddrFromSlice(candidate.IP)
		if !ok {
			continue
		}
		address = address.Unmap()
		if !isPublicEmojiCDNIP(address) {
			continue
		}
		connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address.String(), port))
		if err == nil {
			return connection, nil
		}
	}
	return nil, errors.New("表情 CDN 主机没有可连接的公网地址")
}

// isPublicEmojiCDNIP 排除私有、回环、链路本地和运营商级 NAT 地址
func isPublicEmojiCDNIP(address netip.Addr) bool {
	return address.IsValid() && address.IsGlobalUnicast() && !address.IsPrivate() &&
		!address.IsLoopback() && !address.IsLinkLocalUnicast() && !address.IsLinkLocalMulticast() &&
		!address.IsUnspecified() && !carrierGradeNAT.Contains(address)
}
