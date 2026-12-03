package emoji

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// openLibrary 打开测试表情库，并确保临时目录清理前释放句柄
func openLibrary(t *testing.T, root string) *Library {
	t.Helper()
	library, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := library.Close(); err != nil {
			t.Error(err)
		}
	})
	return library
}

// TestMetadataPersistence 验证原生标识归一化、重复保存和仅元数据持久化
func TestMetadataPersistence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "表情 #100%")
	library := openLibrary(t, root)
	upper := strings.Repeat("AB12", 8)
	entry, err := library.Save(t.Context(), upper, "  开心\n大笑 ", "高兴", "认可", "分享时")
	if err != nil || entry.ID != strings.ToLower(upper) || entry.Desc != "开心 大笑" || entry.CreatedAt.IsZero() {
		t.Fatalf("首次保存 = %+v, %v", entry, err)
	}
	if err := library.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(root, "emojis"))
	if err != nil || len(files) != 1 || files[0].Name() != "library.db" {
		t.Fatalf("关闭后的文件 = %v, %v", files, err)
	}

	reopened := openLibrary(t, root)
	got, err := reopened.Get(t.Context(), upper)
	if err != nil || got != entry {
		t.Fatalf("重启后读取 = %+v, %v", got, err)
	}
	got, err = reopened.Save(t.Context(), entry.ID, "更改描述", "不同情绪", "不同含义", "不同场景")
	if err != nil || got != entry {
		t.Fatalf("重复保存 = %+v, %v", got, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("关闭后不能清理目录: %v", err)
	}
}

// TestValidationAndCancellation 验证输入边界及取消操作不落库
func TestValidationAndCancellation(t *testing.T) {
	library := openLibrary(t, t.TempDir())
	id := strings.Repeat("ab", 16)
	if NormalizeMD5(" \t"+strings.ToUpper(id)+"\n") != id {
		t.Fatal("未正确归一化微信 MD5")
	}
	for _, invalid := range []string{"", id[:31], id + id, strings.Repeat("g", 32), id[1:] + "/"} {
		if NormalizeMD5(invalid) != "" {
			t.Fatal("接受了非法 MD5")
		}
		if _, err := library.Save(t.Context(), invalid, "", "好", "认可", "鼓励"); err == nil {
			t.Fatal("保存非法 MD5 未报错")
		}
	}
	for _, fields := range [][3]string{{" ", "认可", "鼓励"}, {"好", "", "鼓励"}, {"好", "认可", "\xff"}} {
		if _, err := library.Save(t.Context(), id, "", fields[0], fields[1], fields[2]); err == nil {
			t.Fatal("保存无效分析未报错")
		}
	}
	for _, invalid := range []string{strings.Repeat("a", MaxSearchTerm+1), "\xff"} {
		if _, err := library.Search(t.Context(), invalid); err == nil {
			t.Fatal("接受了无效搜索词")
		}
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := library.Save(canceled, id, "", "好", "认可", "鼓励"); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消保存 = %v", err)
	}
	if _, err := library.Search(canceled, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消搜索 = %v", err)
	}
	if _, err := library.Get(canceled, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消读取 = %v", err)
	}
	if _, err := library.Get(t.Context(), id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("无效保存后读取 = %v", err)
	}
}

// TestCanAddPreflight 验证去重、每日配额、全库配额和取消请求的只读预检
func TestCanAddPreflight(t *testing.T) {
	library := openLibrary(t, t.TempDir())
	id := strings.Repeat("e", 32)
	available, err := library.CanAdd(t.Context(), " "+strings.ToUpper(id)+" ")
	if err != nil || !available {
		t.Fatalf("新 MD5 有配额时 = %v, %v", available, err)
	}
	if available, err := library.CanAdd(t.Context(), "invalid"); err != nil || available {
		t.Fatalf("无效 MD5 的预检 = %v, %v", available, err)
	}
	if _, err := library.Save(t.Context(), id, "", "高兴", "认可", "鼓励"); err != nil {
		t.Fatal(err)
	}
	if available, err := library.CanAdd(t.Context(), id); err != nil || available {
		t.Fatalf("重复 MD5 的预检 = %v, %v", available, err)
	}

	_, err = library.db.ExecContext(t.Context(), `INSERT INTO daily_additions (day, added)
		VALUES (?, ?) ON CONFLICT(day) DO UPDATE SET added = excluded.added`, time.Now().Local().Format(time.DateOnly), maxDailyEmojis)
	if err != nil {
		t.Fatal(err)
	}
	newID := strings.Repeat("d", 32)
	if available, err := library.CanAdd(t.Context(), newID); err != nil || available {
		t.Fatalf("当日新增已满时预检 = %v, %v", available, err)
	}

	_, err = library.db.ExecContext(t.Context(), `DELETE FROM daily_additions;
		WITH RECURSIVE ids(num) AS (
			VALUES(1) UNION ALL SELECT num + 1 FROM ids WHERE num < 498
		) INSERT INTO emojis (`+entryColumns+`) SELECT printf('%032x', num), '', '好', '认可', '鼓励', 0 FROM ids`)
	if err != nil {
		t.Fatal(err)
	}
	if available, err := library.CanAdd(t.Context(), newID); err != nil || !available {
		t.Fatalf("尚有总量名额时预检 = %v, %v", available, err)
	}
	_, err = library.db.ExecContext(t.Context(), `INSERT INTO emojis (`+entryColumns+`) VALUES (?, '', '好', '认可', '鼓励', 0)`, strings.Repeat("c", 32))
	if err != nil {
		t.Fatal(err)
	}
	if available, err := library.CanAdd(t.Context(), newID); err != nil || available {
		t.Fatalf("全库条目已满时预检 = %v, %v", available, err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := library.CanAdd(canceled, newID); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消预检 = %v", err)
	}
}

// TestSearchRanking 验证多词跨字段匹配、同分按时间排序和结果上限
func TestSearchRanking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		library := openLibrary(t, t.TempDir())
		for index := range 13 {
			desc := ""
			if index == 0 || index == 2 {
				desc = "CAFÉ_100%"
			}
			if _, err := library.Save(t.Context(), fmt.Sprintf("%032x", index), desc, "好", "认可", "朋友"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
		}
		got, err := library.Search(t.Context(), "café 朋友")
		if err != nil || len(got) != 10 {
			t.Fatalf("多词搜索返回 %d 条, %v", len(got), err)
		}
		for position, index := range []int{2, 0, 12, 11, 10, 9, 8, 7, 6, 5} {
			if got[position].ID != fmt.Sprintf("%032x", index) {
				t.Fatalf("多词搜索第 %d 条不符合排序", position+1)
			}
		}
		got, err = library.Search(t.Context(), "_100%")
		if err != nil || len(got) != 2 {
			t.Fatalf("字面子串搜索返回 %d 条, %v", len(got), err)
		}
		got, err = library.Search(t.Context(), "")
		if err != nil || len(got) != 10 || got[0].ID != fmt.Sprintf("%032x", 12) {
			t.Fatalf("空搜索返回 %v, %v", got, err)
		}
	})
}

// TestDailyQuotaAcrossHandles 验证跨实例竞争、重启和本地午夜的配额边界
func TestDailyQuotaAcrossHandles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		first, second := openLibrary(t, root), openLibrary(t, root)
		now := time.Now().Local()
		midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
		time.Sleep(midnight.Sub(now) - time.Minute)

		for index := range 19 {
			if _, err := first.Save(t.Context(), fmt.Sprintf("%032x", index), "", "好", "认可", "鼓励"); err != nil {
				t.Fatal(err)
			}
		}
		winner := raceForLastSlot(t, first, second, errDailyLimit)
		for _, library := range []*Library{first, second} {
			if err := library.Close(); err != nil {
				t.Fatal(err)
			}
		}
		reopened := openLibrary(t, root)
		got, err := reopened.Save(t.Context(), winner.ID, "", "", "", "")
		if err != nil || got != winner {
			t.Fatalf("满额后重复保存 = %+v, %v", got, err)
		}
		freshID := strings.Repeat("d", 32)
		if _, err := reopened.Save(t.Context(), freshID, "", "好", "认可", "鼓励"); !errors.Is(err, errDailyLimit) {
			t.Fatalf("重启后未保留当日新增配额: %v", err)
		}
		time.Sleep(time.Minute)
		if _, err := reopened.Save(t.Context(), freshID, "", "好", "认可", "鼓励"); err != nil {
			t.Fatalf("本地午夜后配额未重置: %v", err)
		}
	})
}

// TestTotalQuotaAcrossHandles 验证历史记录占用总量，但不占新增的每日配额
func TestTotalQuotaAcrossHandles(t *testing.T) {
	root := t.TempDir()
	first, second := openLibrary(t, root), openLibrary(t, root)
	_, err := first.db.ExecContext(t.Context(), `WITH RECURSIVE ids(num) AS (
		VALUES(1) UNION ALL SELECT num + 1 FROM ids WHERE num < 499
	) INSERT INTO emojis (`+entryColumns+`) SELECT printf('%032x', num), '', '好', '认可', '鼓励', 0 FROM ids`)
	if err != nil {
		t.Fatal(err)
	}
	winner := raceForLastSlot(t, first, second, errLibraryFull)
	got, err := first.Save(t.Context(), winner.ID, "其他描述", "其他情绪", "其他含义", "其他场景")
	if err != nil || got != winner {
		t.Fatalf("总量已满时重复保存 = %+v, %v", got, err)
	}
	legacyID := strings.Repeat("c", 32)
	oldFile := writeLegacy(t, root, strings.Repeat("a", 64), legacyID, "旧条目", time.Now())
	reopened := openLibrary(t, root)
	if _, err := reopened.Get(t.Context(), legacyID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("迁移绕过了全库上限: %v", err)
	}
	if _, err := os.Stat(oldFile); err != nil {
		t.Fatalf("超限未导入的旧文件没有保留: %v", err)
	}
}

// raceForLastSlot 让不同连接同时争抢最后一个名额，并检查失败的写入已回滚
func raceForLastSlot(t *testing.T, first, second *Library, limit error) Entry {
	t.Helper()
	type outcome struct {
		id    string // 尝试保存的标识
		entry Entry  // 返回的表情
		err   error  // 保存结果
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for index, library := range []*Library{first, second} {
		go func() {
			<-start
			id := fmt.Sprintf("%032x", 1000+index)
			entry, err := library.Save(t.Context(), id, "", "好", "认可", "鼓励")
			results <- outcome{id: id, entry: entry, err: err}
		}()
	}
	close(start)
	var winner Entry
	successes := 0
	for range 2 {
		result := <-results
		if result.err == nil {
			winner = result.entry
			successes++
		} else if !errors.Is(result.err, limit) {
			t.Errorf("争抢名额返回意外错误: %v", result.err)
		} else if _, err := first.Get(t.Context(), result.id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("超额写入未回滚: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("争抢一个名额，成功 %d 次", successes)
	}
	return winner
}
