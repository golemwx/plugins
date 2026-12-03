package emoji

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeLegacy 写入旧版索引格式，不创建对应的图片文件
func writeLegacy(t *testing.T, root, sha, md5, desc string, created time.Time) string {
	t.Helper()
	dir := filepath.Join(root, "emojis")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"id": sha, "media_md5": md5, "description": desc, "created_at": created,
		"emotion": "高兴", "meaning": "认可", "usage": "分享时", "mime_type": "image/gif", "extra": "legacy-only-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sha+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLegacyMigration 验证按原生标识可重入导入、不依赖图片、不改旧文件且不占每日配额
func TestLegacyMigration(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "emojis")
	sha := strings.Repeat("1", 64)
	md5 := strings.Repeat("CD", 16)
	created := time.Now().UTC()
	indexPath := writeLegacy(t, root, sha, md5, "原始描述", created)
	writeLegacy(t, root, strings.Repeat("2", 64), strings.ToLower(md5), "冲突描述", created.Add(time.Second))
	writeLegacy(t, root, strings.Repeat("3", 64), "", "没有标识", created)
	writeLegacy(t, root, strings.Repeat("4", 64), sha, "错误标识", created)
	oldImage := filepath.Join(dir, strings.Repeat("3", 64)+".bin")
	for _, path := range []string{oldImage, filepath.Join(dir, "用户配置.json")} {
		if err := os.WriteFile(path, []byte("不属于迁移内容"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}

	library := openLibrary(t, root)
	want := Entry{ID: strings.ToLower(md5), Desc: "原始描述", Emotion: "高兴", Meaning: "认可", Usage: "分享时", CreatedAt: created}
	entries, err := library.Search(t.Context(), "")
	if err != nil || len(entries) != 1 || entries[0] != want {
		t.Fatalf("首次迁移 = %+v, %v", entries, err)
	}
	if err := library.Close(); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, "library.db"))
	if err != nil || bytes.Contains(stored, []byte("legacy-only-secret")) || bytes.Contains(stored, []byte(sha)) {
		t.Fatalf("数据库保存了旧版的非必要字段或无法读取: %v", err)
	}
	after, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("迁移修改了旧索引: %v", err)
	}
	if data, err := os.ReadFile(oldImage); err != nil || string(data) != "不属于迁移内容" {
		t.Fatalf("迁移修改了已有图片: %v", err)
	}

	if err := os.WriteFile(indexPath, []byte("迁移完成后不应重复读取旧索引"), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := openLibrary(t, root)
	got, err := reopened.Save(t.Context(), md5, "", "", "", "")
	if err != nil || got != want {
		t.Fatalf("重复导入或保存覆盖了成熟分析: %+v, %v", got, err)
	}
	for index := range 20 {
		if _, err := reopened.Save(t.Context(), fmt.Sprintf("%032x", index), "", "好", "认可", "鼓励"); err != nil {
			t.Fatalf("迁移或重复保存占用了当天配额: %v", err)
		}
	}
	if _, err := reopened.Save(t.Context(), strings.Repeat("f", 32), "", "好", "认可", "鼓励"); !errors.Is(err, errDailyLimit) {
		t.Fatalf("达到每日新增上限后 = %v", err)
	}
}

// TestFailedMigrationRollsBackAndCloses 验证迁移错误不泄漏标识，可立即移动数据库并重新启动
func TestFailedMigrationRollsBackAndCloses(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "emojis")
	initial := openLibrary(t, root)
	if _, err := initial.db.ExecContext(t.Context(), `PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	md5 := strings.Repeat("a", 32)
	valid := writeLegacy(t, root, strings.Repeat("1", 64), md5, "先导入", time.Now())
	badSHA := strings.Repeat("2", 64)
	invalid := filepath.Join(dir, badSHA+".json")
	if err := os.WriteFile(invalid, []byte(`{"media_md5":"`+md5+`","created_at":"`+md5+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	library, err := New(root)
	if library != nil || err == nil || strings.Contains(err.Error(), badSHA) || strings.Contains(err.Error(), md5) {
		if library != nil {
			_ = library.Close()
		}
		t.Fatal("迁移未安全地报告失败")
	}
	path := filepath.Join(dir, "library.db")
	if err := os.Rename(path, path+".hold"); err != nil {
		t.Fatalf("迁移失败后未释放文件句柄: %v", err)
	}
	if err := os.Rename(path+".hold", path); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []string{valid, invalid} {
		if err := os.Remove(fixture); err != nil {
			t.Fatal(err)
		}
	}
	reopened := openLibrary(t, root)
	if _, err := reopened.Get(t.Context(), md5); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("迁移失败后存在部分导入: %v", err)
	}
}

// TestFailedStartupClosesDatabase 验证打开损坏的数据库不会占用临时目录
func TestFailedStartupClosesDatabase(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "emojis")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "library.db")
	if err := os.WriteFile(path, []byte("无效 SQLite 文件"), 0o600); err != nil {
		t.Fatal(err)
	}
	if library, err := New(root); err == nil || library != nil {
		t.Fatal("接受了损坏的数据库")
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("启动失败后未释放数据库: %v", err)
	}
}
