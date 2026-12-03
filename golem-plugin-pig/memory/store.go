package memory

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/golemwx/plugins/pig/conversation"
)

const (
	// defaultMaxMemoryBytes 限制单个会话记忆文件大小
	defaultMaxMemoryBytes = 32 * 1024
	// maxMemoryEntryBytes 限制单条 Agent 记忆内容
	maxMemoryEntryBytes = 4096
)

// Store 按会话隔离长期记忆。
type Store struct {
	root string
	mu   sync.Mutex
}

// New 创建绑定到插件数据目录的记忆存储。
func New(dataDir string) *Store {
	return &Store{root: filepath.Join(dataDir, "memory")}
}

func (store *Store) localPath(conversationID string, isGroup bool) string {
	localDir := "private"
	if isGroup {
		localDir = "groups"
	}
	return filepath.Join(store.root, localDir, conversation.Hash(conversationID)+".md")
}

// Read 组合全局只读记忆与当前会话记忆。
func (store *Store) Read(conversationID string, isGroup bool) (string, error) {
	localPath := store.localPath(conversationID, isGroup)
	globalPath := filepath.Join(store.root, "global.md")
	store.mu.Lock()
	defer store.mu.Unlock()
	local, err := readLimitedTextFile(localPath, defaultMaxMemoryBytes)
	if err != nil {
		return "", err
	}
	global, err := readLimitedTextFile(globalPath, defaultMaxMemoryBytes)
	if err != nil {
		return "", err
	}
	var result strings.Builder
	if global != "" {
		result.WriteString("## 全局记忆（只读）\n")
		result.WriteString(global)
	}
	if local != "" {
		if result.Len() > 0 {
			result.WriteString("\n\n")
		}
		result.WriteString("## 当前会话记忆\n")
		result.WriteString(local)
	}
	if result.Len() == 0 {
		return "当前会话没有长期记忆。", nil
	}
	return result.String(), nil
}

// searchMemory 在当前会话和全局记忆中查找匹配行
func (store *Store) Search(conversationID string, isGroup bool, query string) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 128 {
		return "", errors.New("搜索关键词不能为空且不能超过 128 字节")
	}
	content, err := store.Read(conversationID, isGroup)
	if err != nil {
		return "", err
	}
	needle := strings.ToLower(query)
	var matches []string
	scanner := bufio.NewScanner(strings.NewReader(content))
	scanner.Buffer(make([]byte, 1024), 8*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(strings.ToLower(line), needle) {
			matches = append(matches, line)
			if len(matches) == 50 {
				break
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "没有找到匹配的记忆。", nil
	}
	return strings.Join(matches, "\n"), nil
}

// appendMemory 将一条长度受限的事实追加到当前会话记忆
func (store *Store) Append(conversationID string, isGroup bool, content string) error {
	content = strings.TrimSpace(content)
	if content == "" || len(content) > maxMemoryEntryBytes || !utf8.ValidString(content) {
		return errors.New("记忆内容不能为空，且须为不超过 4 KiB 的 UTF-8 文本")
	}
	content = strings.Map(func(character rune) rune {
		if character == '\n' || character == '\r' || character == '\t' {
			return ' '
		}
		return character
	}, content)
	path := store.localPath(conversationID, isGroup)
	store.mu.Lock()
	defer store.mu.Unlock()
	existing, err := readLimitedTextFile(path, defaultMaxMemoryBytes)
	if err != nil {
		return err
	}
	entry := fmt.Sprintf("- %s: %s\n", time.Now().UTC().Format(time.RFC3339), content)
	if len(existing)+len(entry) > defaultMaxMemoryBytes {
		return errors.New("当前会话记忆已达到 32 KiB 上限")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(file, entry); err != nil {
		return errors.Join(err, file.Close())
	}
	return file.Close()
}

// Reset 删除一个会话的长期记忆文件。
func (store *Store) Reset(conversationID string, isGroup bool) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	return clearMemoryFile(store.localPath(conversationID, isGroup))
}

// ResetAll 删除全部会话记忆及全局记忆文件。
func (store *Store) ResetAll() error {
	store.mu.Lock()
	defer store.mu.Unlock()
	var resetErrors []error
	for _, directory := range []string{"groups", "private"} {
		resetErrors = append(resetErrors, removeRegularFiles(filepath.Join(store.root, directory))...)
	}
	resetErrors = append(resetErrors, clearMemoryFile(filepath.Join(store.root, "global.md")))
	return errors.Join(resetErrors...)
}

func removeRegularFiles(directory string) []error {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []error{err}
	}
	var removeErrors []error
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil {
			removeErrors = append(removeErrors, err)
		}
	}
	return removeErrors
}

// readLimitedTextFile 以大小和 UTF-8 校验读取普通文本文件
func readLimitedTextFile(path string, limit int) (string, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return "", errors.New("记忆文件不是普通文本或超过 32 KiB 上限")
	}
	content, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return "", err
	}
	if len(content) > limit || !utf8.Valid(content) {
		return "", errors.New("记忆文件超过大小限制或不是有效 UTF-8")
	}
	return string(content), nil
}

// clearMemoryFile 删除指定的会话记忆文件
func clearMemoryFile(path string) error {
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else {
		return err
	}
}
