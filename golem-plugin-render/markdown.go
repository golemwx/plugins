package main

import (
	"image"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const (
	// maxMarkdownBytes 限制解析语法树前的原文大小
	maxMarkdownBytes = 64 << 10
	// maxMarkdownGrid 限制 GFM 补齐缺失表格单元格时的潜在规模
	maxMarkdownGrid = 64 << 10
)

// layoutMarkdown 使用 CommonMark/GFM 语法解析并布局安全的静态内容
func (page *renderPage) layoutMarkdown(markdown string, box textBox, size int) error {
	if err := page.ctx.Err(); err != nil {
		return err
	}
	if len(markdown) > maxMarkdownBytes {
		return canvasLimitError()
	}
	markdown = strings.ReplaceAll(strings.ReplaceAll(markdown, "\r\n", "\n"), "\r", "\n")
	lineCount, maxPipes := 0, 0
	for line := range strings.SplitSeq(markdown, "\n") {
		lineCount++
		maxPipes = max(maxPipes, strings.Count(line, "|"))
	}
	if maxPipes > maxMarkdownGrid/lineCount {
		return canvasLimitError()
	}
	source := []byte(markdown)
	document := goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser().Parse(text.NewReader(source))
	return page.renderBlocks(document, source, box, size, 0)
}

// renderBlocks 顺序排版块节点，并限制容器嵌套深度
func (page *renderPage) renderBlocks(parent ast.Node, source []byte, box textBox, size, depth int) error {
	if depth > 16 {
		return canvasLimitError()
	}
	for current := parent.FirstChild(); current != nil; current = current.NextSibling() {
		if err := page.ctx.Err(); err != nil {
			return err
		}
		if err := page.renderBlock(current, source, box, size, depth); err != nil {
			return err
		}
	}
	return nil
}

// renderBlock 绘制一个 CommonMark 或 GFM 块节点
func (page *renderPage) renderBlock(node ast.Node, source []byte, box textBox, size, depth int) error {
	switch block := node.(type) {
	case *ast.Heading:
		titleSize := max(size, size*(9-block.Level)/6)
		style := spanStyle{role: boldFont}
		if err := page.addText(inlineSpans(block, source, style), box, titleSize); err != nil {
			return err
		}
		return page.advance(size / 3)
	case *ast.Paragraph:
		if err := page.addText(inlineSpans(block, source, spanStyle{}), box, size); err != nil {
			return err
		}
		return page.advance(size / 3)
	case *ast.TextBlock:
		return page.addText(inlineSpans(block, source, spanStyle{}), box, size)
	case *ast.CodeBlock, *ast.FencedCodeBlock:
		preformatted := strings.TrimSuffix(string(block.Lines().Value(source)), "\n")
		codeSpans := []span{{text: preformatted}}
		codeBox := box.inset(size/3, size/3)
		lines, err := page.layoutText(codeSpans, codeBox, size)
		if err != nil {
			return err
		}
		top := page.height
		padding := size / 3
		linePixels := len(lines) * lineHeight(size)
		codeWidth := box.width
		if page.autoWidth {
			codeWidth = padding * 2
			for _, line := range lines {
				codeWidth = max(codeWidth, line.width+padding*2)
			}
		}
		page.addRect(image.Rect(box.left, top, box.left+codeWidth, top+linePixels+2*padding), page.muted(7))
		page.addLines(lines, codeBox, top+padding, size)
		return page.advance(linePixels + 2*padding + size/3)
	case *ast.Blockquote:
		start := page.height
		quoteBox := box.inset(size, size/3)
		if err := page.renderBlocks(block, source, quoteBox, size, depth+1); err != nil {
			return err
		}
		page.addRect(image.Rect(box.left, start, box.left+max(2, size/12), page.height), page.muted(42))
		return page.advance(size / 4)
	case *ast.List:
		return page.renderList(block, source, box, size, depth)
	case *ast.ThematicBreak:
		middle := page.height + size/2
		width := box.width
		if page.autoWidth {
			width = min(box.width, defaultCanvasWidth-2*canvasPadding)
		}
		page.addRect(image.Rect(box.left, middle, box.left+width, middle+max(1, size/18)), page.muted(32))
		return page.advance(size)
	case *extensionast.Table:
		return page.renderTable(block, source, box, size)
	case *ast.HTMLBlock, *ast.LinkReferenceDefinition:
		return nil
	default:
		return page.renderBlocks(node, source, box, size, depth+1)
	}
}

// renderList 为列表项目添加有序序号或无序标记
func (page *renderPage) renderList(list *ast.List, source []byte, box textBox, size, depth int) error {
	index := list.Start
	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		marker := "• "
		if list.IsOrdered() {
			marker = strconv.Itoa(index) + ". "
			index++
		}
		lines, err := page.layoutText([]span{{text: marker}}, box, size)
		if err != nil {
			return err
		}
		if len(lines) != 1 {
			return canvasLimitError()
		}
		top := page.height
		page.addLines(lines, box, top, size)
		if err := page.renderBlocks(item, source, box.inset(lines[0].width, 0), size, depth+1); err != nil {
			return err
		}
		if page.height == top {
			if err := page.advance(lineHeight(size)); err != nil {
				return err
			}
		}
	}
	return nil
}

// renderTable 等分列宽，按最高单元格计算行高并保留列对齐
func (page *renderPage) renderTable(table *extensionast.Table, source []byte, box textBox, size int) error {
	columns := len(table.Alignments)
	padding := size / 4
	if columns == 0 || box.width/columns < size+2*padding {
		return canvasLimitError()
	}
	tableWidth := box.width
	if page.autoWidth {
		columnWidths := make([]int, columns)
		for row := table.FirstChild(); row != nil; row = row.NextSibling() {
			for index, cell := 0, row.FirstChild(); cell != nil && index < columns; index, cell = index+1, cell.NextSibling() {
				lines, err := page.layoutText(inlineSpans(cell, source, spanStyle{}), textBox{width: box.width}, size)
				if err != nil {
					return err
				}
				for _, line := range lines {
					columnWidths[index] = max(columnWidths[index], line.width)
				}
			}
		}
		tableWidth = 0
		for _, width := range columnWidths {
			tableWidth += width + 2*padding
		}
		tableWidth = min(box.width, max(columns*(size+2*padding), tableWidth))
	}
	tableBox := textBox{left: box.left, width: tableWidth}
	for row := table.FirstChild(); row != nil; row = row.NextSibling() {
		top, rows := page.height, 1
		style := spanStyle{}
		if row.Kind() == extensionast.KindTableHeader {
			style.role = boldFont
		}
		for index, cell := 0, row.FirstChild(); cell != nil && index < columns; index, cell = index+1, cell.NextSibling() {
			left := box.left + index*tableBox.width/columns
			right := box.left + (index+1)*tableBox.width/columns
			column := textBox{left: left + padding, width: right - left - 2*padding}
			lines, err := page.layoutText(inlineSpans(cell, source, style), column, size)
			if err != nil {
				return err
			}
			rows = max(rows, len(lines))
			for lineIndex, line := range lines {
				offset := 0
				switch table.Alignments[index] {
				case extensionast.AlignRight:
					offset = column.width - line.width
				case extensionast.AlignCenter:
					offset = (column.width - line.width) / 2
				}
				page.addLines(lines[lineIndex:lineIndex+1], column.inset(max(0, offset), 0), top+padding+lineIndex*lineHeight(size), size)
			}
		}
		if err := page.advance(rows*lineHeight(size) + 2*padding); err != nil {
			return err
		}
		page.addRect(image.Rect(box.left, page.height-1, box.left+tableBox.width, page.height), page.muted(32))
	}
	return page.advance(size / 3)
}

// inlineSpans 从 Markdown 行内 AST 提取带样式的可见文本
func inlineSpans(parent ast.Node, source []byte, initial spanStyle) []span {
	var spans []span
	var visit func(ast.Node, spanStyle)
	visit = func(parent ast.Node, style spanStyle) {
		for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
			if textNode, ok := child.(*ast.Text); ok {
				value := textNode.Value(source)
				if !style.code && !textNode.IsRaw() {
					value = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(value)))
				}
				content := string(value)
				if style.code {
					content = strings.ReplaceAll(content, "\n", " ")
				} else if textNode.HardLineBreak() {
					content += "\n"
				} else if textNode.SoftLineBreak() {
					content += " "
				}
				spans = append(spans, span{text: content, style: style})
				continue
			}
			if stringNode, ok := child.(*ast.String); ok {
				spans = append(spans, span{text: string(stringNode.Value), style: style})
				continue
			}
			if _, hidden := child.(*ast.RawHTML); hidden {
				continue
			}
			nextStyle := style
			switch node := child.(type) {
			case *ast.Emphasis:
				if node.Level > 1 {
					nextStyle.role = boldFont
				} else {
					nextStyle.role = italicFont
				}
			case *ast.CodeSpan:
				nextStyle.code = true
			case *ast.Link:
				nextStyle.link = true
			case *ast.AutoLink:
				nextStyle.link = true
				spans = append(spans, span{text: string(node.Label(source)), style: nextStyle})
			case *extensionast.Strikethrough:
				nextStyle.strike = true
			case *extensionast.TaskCheckBox:
				label := "[ ] "
				if node.IsChecked {
					label = "[x] "
				}
				spans = append(spans, span{text: label, style: style})
			}
			visit(child, nextStyle)
		}
	}
	visit(parent, initial)
	return spans
}
