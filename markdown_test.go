package main

import (
	"strings"
	"testing"
)

func TestMarkdownPlainTextStripsMarkup(t *testing.T) {
	src := "## 标题 **重点**\n\n正文 *斜体* 和 `行内代码`，[链接](https://example.com)。\n\n- 第一项\n- [x] 已完成\n\n<script>alert(1)</script>"
	got := oneLine(markdownPlainText(src))
	for _, want := range []string{"标题 重点", "正文 斜体 和 行内代码", "链接", "第一项", "已完成"} {
		if !strings.Contains(got, want) {
			t.Fatalf("plain text missing %q: %q", want, got)
		}
	}
	// 与主站 MarkdownPlainText 一致：只剥离标记/标签，不额外改写任务列表或脚本文本内容
	// （原生控件不会执行 HTML，脚本只当普通文字）。
	for _, unwanted := range []string{"##", "**", "`", "<script>"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("plain text should not contain %q: %q", unwanted, got)
		}
	}
}

func TestParseMarkdownBlocks(t *testing.T) {
	src := "## 标题 **重点**\n\n正文 *斜体* 和 `code`，[链接](/foo)。\n\n- 第一项\n- [x] 已完成\n\n> 引用\n\n```go\nfmt.Println(1)\n```\n\n<script>alert(1)</script>"
	blocks := parseMarkdownBlocks(src, "https://box.example/_/0001/1")
	var heading, list, quote, code, hr bool
	link := ""
	var listMarkers []string
	var text strings.Builder
	for _, b := range blocks {
		switch b.Kind {
		case mdHeading:
			heading = heading || b.Level == 2
		case mdListItem:
			list = true
			listMarkers = append(listMarkers, b.Marker)
		case mdParagraph:
			if b.Quote {
				quote = true
			}
		case mdCode:
			code = true
			if !strings.Contains(b.Code, "fmt.Println(1)") {
				t.Fatalf("code block lost content: %q", b.Code)
			}
		case mdHorizontalRule:
			hr = true
		}
		for _, r := range b.Runs {
			text.WriteString(r.Text)
			if r.Link != "" {
				link = r.Link
			}
		}
		text.WriteString(b.Code)
	}
	if !heading || !list || !quote || !code {
		t.Fatalf("missing blocks heading=%v list=%v quote=%v code=%v", heading, list, quote, code)
	}
	if link != "https://box.example/foo" {
		t.Fatalf("relative link resolved to %q", link)
	}
	if len(listMarkers) < 2 || listMarkers[1] != "☑" {
		t.Fatalf("task list marker not parsed: %v", listMarkers)
	}
	if strings.Contains(text.String(), "alert(1)") {
		t.Fatalf("script content should be dropped: %q", text.String())
	}
	_ = hr
}

func TestMarkdownInlineFormatting(t *testing.T) {
	blocks := parseMarkdownBlocks("**粗体** *斜体* ~~删除~~ `code` ~sub~ x^2^", "")
	if len(blocks) == 0 {
		t.Fatal("no blocks")
	}
	var bold, italic, strike, code, sub, sup bool
	for _, b := range blocks {
		for _, r := range b.Runs {
			bold = bold || r.Bold
			italic = italic || r.Italic
			strike = strike || r.Strike
			code = code || r.Code
			sub = sub || r.Subscript
			sup = sup || r.Superscript
		}
	}
	if !bold || !italic || !strike || !code || !sub || !sup {
		t.Fatalf("inline styles missing bold=%v italic=%v strike=%v code=%v sub=%v sup=%v", bold, italic, strike, code, sub, sup)
	}
}
