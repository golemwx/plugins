package policy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSystemOneClassifierShouldReply 验证请求契约、概率阈值和失败响应
func TestSystemOneClassifierShouldReply(t *testing.T) {
	tests := []struct {
		name     string
		response string
		want     bool
		wantErr  bool
	}{
		{name: "positive answer", response: `{"answers":{"should_reply":{"noul":0.8}}}`, want: true},
		{name: "negative answer", response: `{"answers":{"should_reply":{"noul":0.2}}}`, want: false},
		{name: "missing answer", response: `{"answers":{}}`, wantErr: true},
		{name: "invalid json", response: `{`, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Method != http.MethodPost || request.Header.Get("Authorization") != "Bearer test-secret" {
					t.Errorf("request method/header = %s/%q", request.Method, request.Header.Get("Authorization"))
				}
				var payload struct {
					State map[string]string `json:"state"`
				}
				if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
					t.Errorf("decode request: %v", err)
				}
				if payload.State["conversation_type"] != "group" || payload.State["message"] != "hello" {
					t.Errorf("request state = %#v", payload.State)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(test.response))
			}))
			defer server.Close()

			t.Setenv("PIG_TEST_SYSTEMONE_KEY", "test-secret")
			classifier := NewSystemOneClassifier(SystemOneConfig{
				WorkspaceID:  "workspace",
				Region:       "cn-beijing",
				APIKeyEnv:    "PIG_TEST_SYSTEMONE_KEY",
				YesThreshold: 0.5,
			})
			classifier.endpoint = server.URL
			got, err := classifier.ShouldReply(t.Context(), "hello")
			if (err != nil) != test.wantErr {
				t.Fatalf("ShouldReply() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("ShouldReply() = %t, want %t", got, test.want)
			}
		})
	}
}

// TestSystemOneClassifierDoesNotFollowRedirect 验证意图 API 不跟随重定向
func TestSystemOneClassifierDoesNotFollowRedirect(t *testing.T) {
	t.Setenv("PIG_TEST_SYSTEMONE_KEY", "test-secret")
	targetCalled := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		targetCalled = true
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	classifier := NewSystemOneClassifier(SystemOneConfig{
		WorkspaceID:  "workspace",
		Region:       "cn-beijing",
		APIKeyEnv:    "PIG_TEST_SYSTEMONE_KEY",
		YesThreshold: 0.5,
	})
	classifier.endpoint = redirect.URL
	if _, err := classifier.ShouldReply(t.Context(), "hello"); err == nil {
		t.Fatal("ShouldReply() accepted a redirect")
	}
	if targetCalled {
		t.Fatal("redirect target received a request")
	}
}

// TestContainsMention 验证点名匹配的规范化和边界规则
func TestContainsMention(t *testing.T) {
	tests := []struct {
		name    string
		content string
		mention string
		want    bool
	}{
		{name: "full width case normalization", content: "你好，ＰＩＧ！", mention: "pig", want: true},
		{name: "at prefix", content: "@阿祖 帮忙看看", mention: "阿祖", want: true},
		{name: "punctuation boundary", content: "阿祖，你好", mention: "阿祖", want: true},
		{name: "reject embedded latin substring", content: "mypiggy", mention: "pig", want: false},
		{name: "reject longer name", content: "阿祖同学", mention: "阿祖", want: false},
		{name: "empty mention", content: "hello", mention: "  ", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ContainsMention(test.content, test.mention); got != test.want {
				t.Fatalf("ContainsMention(%q, %q) = %t, want %t", test.content, test.mention, got, test.want)
			}
		})
	}
	if got := normalizeMentionText(strings.TrimSpace("ＰＩＧ")); got != "pig" {
		t.Fatalf("normalizeMentionText() = %q, want %q", got, "pig")
	}
}
