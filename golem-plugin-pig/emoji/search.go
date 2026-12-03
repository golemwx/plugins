package emoji

import (
	"context"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"
)

// Search 优先返回命中词数较多的表情，同分时优先返回较新的条目
func (library *Library) Search(ctx context.Context, query string) ([]Entry, error) {
	query = strings.TrimSpace(query)
	if len(query) > MaxSearchTerm || !utf8.ValidString(query) {
		return nil, errors.New("表情搜索词过长或编码无效")
	}
	terms := strings.Fields(strings.ToLower(query))
	rows, err := library.db.QueryContext(ctx, `SELECT `+entryColumns+` FROM emojis ORDER BY created_at DESC, md5`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type match struct {
		entry Entry // 候选表情
		score int   // 命中的词项数
	}
	var matches []match
	for rows.Next() {
		entry, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		text := strings.ToLower(strings.Join([]string{entry.Desc, entry.Emotion, entry.Meaning, entry.Usage}, " "))
		score := 0
		for _, term := range terms {
			if strings.Contains(text, term) {
				score++
			}
		}
		if score > 0 || len(terms) == 0 {
			matches = append(matches, match{entry: entry, score: score})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.SliceStable(matches, func(left, right int) bool { return matches[left].score > matches[right].score })
	result := make([]Entry, min(len(matches), maxResults))
	for index := range result {
		result[index] = matches[index].entry
	}
	return result, nil
}
