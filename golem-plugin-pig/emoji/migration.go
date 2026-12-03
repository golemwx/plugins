package emoji

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const maxLegacyIndexSize = 16 * 1024 // 旧版单个 JSON 索引的字节上限

// migrateLegacy 只读取旧版 SHA-256 命名的元数据，保留所有用户文件
func migrateLegacy(ctx context.Context, tx *sql.Tx, root string) error {
	files, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, file := range files {
		digest, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || len(digest) != 64 {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}

		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxLegacyIndexSize {
			return errors.New("旧表情索引不是可读取的小型普通文件")
		}
		data, err := os.ReadFile(filepath.Join(root, file.Name()))
		if err != nil {
			return errors.New("读取旧表情索引失败")
		}
		var legacy struct {
			MediaMD5 string `json:"media_md5"` // 旧版微信原生标识
		}
		if err := json.Unmarshal(data, &legacy); err != nil {
			return errors.New("解析旧表情索引失败")
		}
		id := NormalizeMD5(legacy.MediaMD5)
		if id == "" {
			continue
		}
		var entry Entry
		if err := json.Unmarshal(data, &entry); err != nil {
			return errors.New("解析旧表情分析失败")
		}
		if !strings.EqualFold(entry.ID, digest) {
			return errors.New("旧表情索引与文件名不匹配")
		}

		entry.ID = id
		if err := entry.normalizeText(); err != nil {
			return err
		}
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = info.ModTime()
		}
		if _, err := insertEntry(ctx, tx, entry); err != nil {
			return err
		}
	}
	return nil
}
