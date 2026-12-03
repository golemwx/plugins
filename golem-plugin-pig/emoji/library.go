package emoji

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	maxSavedEmojis  = 500 // 全库最多保存的表情数
	maxDailyEmojis  = 20  // 每个本地自然日最多新增的表情数
	maxEmojiEmotion = 128 // 情绪文本的字节上限
	maxEmojiMeaning = 512 // 描述和含义文本的字节上限
	maxEmojiUsage   = 512 // 使用场景文本的字节上限
	MaxSearchTerm   = 128 // 搜索词的字节上限
	maxResults      = 10  // 单次搜索返回的条目上限

	entryColumns = `md5, description, emotion, meaning, usage, created_at` // 表情读写共用的列顺序
	selectByMD5  = `SELECT ` + entryColumns + ` FROM emojis WHERE md5 = ?` // 按原生标识查找表情
)

var (
	errLibraryFull = fmt.Errorf("表情库已达到 %d 个条目上限", maxSavedEmojis)
	errDailyLimit  = fmt.Errorf("表情库已达到当日新增 %d 个条目上限", maxDailyEmojis)
)

// Entry 保存可用于微信原生发送的标识及表情分析
type Entry struct {
	ID        string    `json:"id"`                    // 小写微信原生 MD5
	Desc      string    `json:"description,omitempty"` // 微信原描述
	Emotion   string    `json:"emotion"`               // 情绪
	Meaning   string    `json:"meaning"`               // 含义
	Usage     string    `json:"usage"`                 // 使用场景
	CreatedAt time.Time `json:"created_at"`            // 创建时间
}

// Library 通过 SQLite 在多个实例之间共享表情元数据和新增配额
type Library struct {
	db *sql.DB // 表情库连接池
}

// New 打开表情库并导入旧版 JSON 元数据
func New(dataDir string) (*Library, error) {
	root, err := filepath.Abs(filepath.Join(dataDir, "emojis"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("创建表情库目录: %w", err)
	}

	path := filepath.ToSlash(filepath.Join(root, "library.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("打开表情库: %w", err)
	}
	db.SetMaxOpenConns(1)
	library := &Library{db: db}
	if err := library.initialize(context.Background(), root); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("初始化表情库: %w", err)
	}
	return library, nil
}

// initialize 在同一事务内建表和迁移，失败时不留下部分导入的数据
func (library *Library) initialize(ctx context.Context, root string) error {
	tx, err := library.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS emojis (
		md5 TEXT PRIMARY KEY NOT NULL CHECK(length(md5) = 32 AND md5 NOT GLOB '*[^0-9a-f]*'),
		description TEXT NOT NULL, emotion TEXT NOT NULL, meaning TEXT NOT NULL,
		usage TEXT NOT NULL, created_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS daily_additions (day TEXT PRIMARY KEY NOT NULL, added INTEGER NOT NULL)`)
	if err != nil {
		return err
	}
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > 1 {
		return errors.New("表情库版本高于当前支持版本")
	}
	if version == 0 {
		if err := migrateLegacy(ctx, tx, root); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Close 释放数据库连接和文件句柄
func (library *Library) Close() error {
	return library.db.Close()
}

// CanAdd 只读预检某个有效 MD5 是否未入库且尚有新增配额
func (library *Library) CanAdd(ctx context.Context, id string) (bool, error) {
	id = NormalizeMD5(id)
	if id == "" {
		return false, nil
	}
	var available bool
	err := library.db.QueryRowContext(ctx, `SELECT
		NOT EXISTS(SELECT 1 FROM emojis WHERE md5 = ?)
		AND (SELECT COUNT(*) FROM emojis) < ?
		AND COALESCE((SELECT added FROM daily_additions WHERE day = ?), 0) < ?`,
		id, maxSavedEmojis, time.Now().Local().Format(time.DateOnly), maxDailyEmojis).Scan(&available)
	return available, err
}

// NormalizeMD5 去除首尾空白并将 32 位十六进制标识转为小写，无效时返回空串
func NormalizeMD5(value string) string {
	value = strings.TrimSpace(value)
	if len(value) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return strings.ToLower(value)
}

// Save 仅为首次保存的表情写入分析并扣减配额，重复保存返回原条目
func (library *Library) Save(ctx context.Context, md5, desc, emotion, meaning, usage string) (Entry, error) {
	id := NormalizeMD5(md5)
	if id == "" {
		return Entry{}, errors.New("表情 MD5 无效")
	}

	// 立即写事务先取得 SQLite 写锁，再查重和扣减配额，无需进程内互斥锁
	tx, err := library.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanEntry(tx.QueryRowContext(ctx, selectByMD5, id))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Entry{}, err
	}

	now := time.Now()
	entry := Entry{ID: id, Desc: desc, Emotion: emotion, Meaning: meaning, Usage: usage, CreatedAt: now.UTC()}
	if err := entry.normalizeText(); err != nil {
		return Entry{}, err
	}
	inserted, err := insertEntry(ctx, tx, entry)
	if err != nil {
		return Entry{}, err
	}
	if !inserted {
		return Entry{}, errLibraryFull
	}

	result, err := tx.ExecContext(ctx, `INSERT INTO daily_additions (day, added) VALUES (?, 1)
		ON CONFLICT(day) DO UPDATE SET added = added + 1 WHERE added < ?`,
		now.Format(time.DateOnly), maxDailyEmojis)
	if err != nil {
		return Entry{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Entry{}, err
	}
	if count == 0 {
		return Entry{}, errDailyLimit
	}
	if err := tx.Commit(); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

// insertEntry 在全库有余量时插入元数据，不覆盖已有分析，也不处理每日配额
func insertEntry(ctx context.Context, tx *sql.Tx, entry Entry) (bool, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO emojis (`+entryColumns+`)
		SELECT ?, ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM emojis) < ?
		ON CONFLICT(md5) DO NOTHING`, entry.ID, entry.Desc, entry.Emotion, entry.Meaning, entry.Usage,
		entry.CreatedAt.UnixNano(), maxSavedEmojis)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

// Get 按微信原生标识读取表情，不依赖图片文件
func (library *Library) Get(ctx context.Context, id string) (Entry, error) {
	id = NormalizeMD5(id)
	if id == "" {
		return Entry{}, errors.New("表情 MD5 无效")
	}
	entry, err := scanEntry(library.db.QueryRowContext(ctx, selectByMD5, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, fmt.Errorf("没有找到该表情: %w", err)
	}
	return entry, err
}

// scanEntry 将单行或结果集的当前行转换为表情条目
func scanEntry(row interface{ Scan(...any) error }) (Entry, error) {
	var entry Entry
	var createdAt int64
	if err := row.Scan(&entry.ID, &entry.Desc, &entry.Emotion, &entry.Meaning, &entry.Usage, &createdAt); err != nil {
		return Entry{}, err
	}
	entry.CreatedAt = time.Unix(0, createdAt).UTC()
	return entry, nil
}

// normalizeText 统一旧索引和新增条目的文本边界，要求三项分析均有效
func (entry *Entry) normalizeText() error {
	entry.Desc = truncateText(entry.Desc, maxEmojiMeaning)
	entry.Emotion = truncateText(entry.Emotion, maxEmojiEmotion)
	entry.Meaning = truncateText(entry.Meaning, maxEmojiMeaning)
	entry.Usage = truncateText(entry.Usage, maxEmojiUsage)
	if entry.Emotion == "" || entry.Meaning == "" || entry.Usage == "" {
		return errors.New("表情情绪、含义和适用场景不能为空")
	}
	return nil
}

// truncateText 合并空白并按字节截断，不拆分 UTF-8 字符
func truncateText(value string, limit int) string {
	if !utf8.ValidString(value) {
		return ""
	}
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > limit {
		for !utf8.RuneStart(value[limit]) {
			limit--
		}
		value = value[:limit]
	}
	return value
}
