//go:build windows

package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"github.com/russross/blackfriday/v2"
	xhtml "golang.org/x/net/html"
)

// 客户端 Markdown 的目标是与主站 md-body 的常见排版一致：标题、强调、行内代码、
// 代码块、列表/任务列表、引用、表格、链接与上标/下标。渲染前同样做 HTML 白名单处理，
// 只生成自己的绘制结构，不把 html/template 放进原生控件。

var (
	reMDSuperscript = regexp.MustCompile(`\^([^\^\s<>]{1,40})\^`)
	reMDSubscript   = regexp.MustCompile(`(?:^|[^~])~([^~\s<>]{1,40})~(?:[^~]|$)`)
)

func preprocessMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = reMDSuperscript.ReplaceAllString(s, "<sup>$1</sup>")
	return reMDSubscript.ReplaceAllStringFunc(s, func(m string) string {
		idx := strings.Index(m, "~")
		prefix, body := m[:idx], m[idx+1:]
		end := strings.LastIndex(body, "~")
		return prefix + "<sub>" + body[:end] + "</sub>" + body[end+1:]
	})
}

func markdownExtensions() blackfriday.Extensions {
	return (blackfriday.CommonExtensions &^ blackfriday.NoIntraEmphasis) | blackfriday.HardLineBreak
}

// markdownPlainText 用于列表预览/摘要：剥掉 Markdown 标记和 HTML 标签，与主站列表
// 的 MarkdownPlainText 行为一致，避免列表标题里裸露 ##、** 之类符号。
func markdownPlainText(markdown string) string {
	if strings.TrimSpace(markdown) == "" {
		return ""
	}
	raw := blackfriday.Run([]byte(strings.ReplaceAll(strings.ReplaceAll(markdown, "\r\n", "\n"), "\r", "\n")),
		blackfriday.WithExtensions(markdownExtensions()))
	var out strings.Builder
	z := xhtml.NewTokenizer(strings.NewReader(string(raw)))
	for {
		tt := z.Next()
		switch tt {
		case xhtml.ErrorToken:
			return out.String()
		case xhtml.TextToken:
			out.WriteString(string(z.Text()))
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, _ := z.TagName()
			if string(name) == "br" {
				out.WriteString("\n")
			}
		case xhtml.EndTagToken:
			name, _ := z.TagName()
			if mdBlockElement[string(name)] {
				out.WriteString("\n")
			}
		}
	}
}

var mdBlockElement = map[string]bool{
	"p": true, "div": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "ul": true, "ol": true, "li": true,
	"blockquote": true, "pre": true, "table": true, "tr": true,
}

type mdBlockKind uint8

const (
	mdParagraph mdBlockKind = iota
	mdHeading
	mdListItem
	mdCode
	mdHorizontalRule
	mdTableRow
)

type mdRun struct {
	Text        string
	Bold        bool
	Italic      bool
	Code        bool
	Strike      bool
	Underline   bool
	Superscript bool
	Subscript   bool
	Color       walk.Color
	HasColor    bool
	Link        string
	Break       bool
}

type mdBlock struct {
	Kind   mdBlockKind
	Level  int
	Runs   []mdRun
	Code   string
	Indent int
	Marker string
	Quote  bool
	Header bool
}

type mdParser struct {
	blocks  []mdBlock
	baseURL string
}

func parseMarkdownBlocks(text, baseURL string) []mdBlock {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	raw := blackfriday.Run([]byte(preprocessMarkdown(text)), blackfriday.WithExtensions(markdownExtensions()))
	doc, err := xhtml.Parse(strings.NewReader(string(raw)))
	if err != nil {
		return []mdBlock{{Kind: mdParagraph, Runs: []mdRun{{Text: text}}}}
	}
	var body *xhtml.Node
	var findBody func(*xhtml.Node)
	findBody = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "body" {
			body = n
			return
		}
		for c := n.FirstChild; c != nil && body == nil; c = c.NextSibling {
			findBody(c)
		}
	}
	findBody(doc)
	if body == nil {
		return nil
	}
	p := &mdParser{baseURL: baseURL}
	p.walkContainer(body, 0, false)
	return p.blocks
}

func (p *mdParser) walkContainer(parent *xhtml.Node, indent int, quote bool) {
	for n := parent.FirstChild; n != nil; n = n.NextSibling {
		p.walkBlock(n, indent, quote)
	}
}

func (p *mdParser) addBlock(b mdBlock, indent int, quote bool) {
	if len(b.Runs) == 0 && b.Kind != mdHorizontalRule && b.Code == "" {
		return
	}
	b.Indent = indent
	b.Quote = quote
	p.blocks = append(p.blocks, b)
}

func (p *mdParser) walkBlock(n *xhtml.Node, indent int, quote bool) {
	if n.Type == xhtml.TextNode {
		if strings.TrimSpace(n.Data) != "" {
			runs := p.inlineChildren(n, mdInlineState{})
			p.addBlock(mdBlock{Kind: mdParagraph, Runs: runs}, indent, quote)
		}
		return
	}
	if n.Type != xhtml.ElementNode {
		return
	}
	switch n.Data {
	case "p":
		p.addBlock(mdBlock{Kind: mdParagraph, Runs: p.inlineChildren(n, mdInlineState{})}, indent, quote)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		level := int(n.Data[1] - '0')
		p.addBlock(mdBlock{Kind: mdHeading, Level: level, Runs: p.inlineChildren(n, mdInlineState{})}, indent, quote)
	case "blockquote":
		p.walkContainer(n, indent+1, true)
	case "ul":
		p.walkList(n, indent, false, quote)
	case "ol":
		p.walkList(n, indent, true, quote)
	case "pre":
		code := strings.TrimRight(mdNodeText(n), "\n")
		p.addBlock(mdBlock{Kind: mdCode, Code: code}, indent, quote)
	case "hr":
		p.blocks = append(p.blocks, mdBlock{Kind: mdHorizontalRule, Indent: indent, Quote: quote})
	case "table":
		p.walkTable(n, indent, quote)
	case "dl":
		p.walkDefinitionList(n, indent, quote)
	case "div", "section", "article", "main", "header", "footer":
		p.walkContainer(n, indent, quote)
	case "script", "style", "noscript":
		return
	default:
		runs := p.inlineChildren(n, mdInlineState{})
		p.addBlock(mdBlock{Kind: mdParagraph, Runs: runs}, indent, quote)
	}
}

func mdNodeText(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(x *xhtml.Node) {
		if x.Type == xhtml.TextNode {
			b.WriteString(x.Data)
			return
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

type mdInlineState struct {
	bold, italic, code, strike, underline, superscript, subscript bool
	color                                                         walk.Color
	hasColor                                                      bool
	link                                                          string
}

func (p *mdParser) inlineChildren(n *xhtml.Node, st mdInlineState) []mdRun {
	var out []mdRun
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		p.collectInline(c, st, &out)
	}
	return out
}

func mdNormalizeInlineSpace(s string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		} else {
			b.WriteRune(r)
			lastSpace = false
		}
	}
	return b.String()
}

func (p *mdParser) collectInline(n *xhtml.Node, st mdInlineState, out *[]mdRun) {
	switch n.Type {
	case xhtml.TextNode:
		txt := mdNormalizeInlineSpace(n.Data)
		if txt != "" {
			*out = append(*out, mdRun{Text: txt, Bold: st.bold, Italic: st.italic, Code: st.code, Strike: st.strike,
				Underline: st.underline, Superscript: st.superscript, Subscript: st.subscript,
				Color: st.color, HasColor: st.hasColor, Link: st.link})
		}
	case xhtml.ElementNode:
		switch n.Data {
		case "strong", "b":
			ns := st
			ns.bold = true
			p.childrenInline(n, ns, out)
		case "em", "i":
			ns := st
			ns.italic = true
			p.childrenInline(n, ns, out)
		case "del", "s", "strike":
			ns := st
			ns.strike = true
			p.childrenInline(n, ns, out)
		case "u":
			ns := st
			ns.underline = true
			p.childrenInline(n, ns, out)
		case "sup":
			ns := st
			ns.superscript = true
			p.childrenInline(n, ns, out)
		case "sub":
			ns := st
			ns.subscript = true
			p.childrenInline(n, ns, out)
		case "code":
			*out = append(*out, mdRun{Text: mdNodeText(n), Code: true, Bold: st.bold, Italic: st.italic, Strike: st.strike,
				Underline: st.underline, Color: st.color, HasColor: st.hasColor, Link: st.link})
		case "font":
			ns := st
			if c := mdParseColor(mdAttr(n, "color")); c != nil {
				ns.color = *c
				ns.hasColor = true
			}
			p.childrenInline(n, ns, out)
		case "a":
			ns := st
			ns.underline = true
			if href := p.resolveLink(mdAttr(n, "href")); href != "" {
				ns.link = href
			}
			p.childrenInline(n, ns, out)
		case "br":
			*out = append(*out, mdRun{Break: true})
		case "img":
			src := p.resolveLink(mdAttr(n, "src"))
			if src == "" {
				return
			}
			alt := strings.TrimSpace(mdAttr(n, "alt"))
			if alt == "" {
				alt = "图片"
			}
			*out = append(*out, mdRun{Text: "[图片：" + alt + "]", Link: src, Underline: true})
		case "script", "style", "noscript":
			return
		default:
			p.childrenInline(n, st, out)
		}
	}
}

func (p *mdParser) childrenInline(n *xhtml.Node, st mdInlineState, out *[]mdRun) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		p.collectInline(c, st, out)
	}
}

func (p *mdParser) resolveLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https", "mailto":
		return raw
	case "":
		if p.baseURL == "" {
			return ""
		}
		base, err := url.Parse(p.baseURL)
		if err != nil {
			return ""
		}
		return base.ResolveReference(u).String()
	default:
		return ""
	}
}

func mdAttr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func mdParseColor(s string) *walk.Color {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	hex := strings.TrimPrefix(s, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) == 6 {
		var r, g, b uint8
		if _, err := fmt.Sscanf(hex, "%02x%02x%02x", &r, &g, &b); err == nil {
			c := walk.RGB(r, g, b)
			return &c
		}
	}
	colors := map[string]walk.Color{
		"red": walk.RGB(207, 53, 80), "blue": walk.RGB(14, 111, 208), "green": walk.RGB(31, 107, 58),
		"gray": uiColMuted, "grey": uiColMuted, "orange": walk.RGB(159, 90, 0), "purple": walk.RGB(111, 66, 193),
	}
	if c, ok := colors[strings.ToLower(s)]; ok {
		return &c
	}
	return nil
}

func (p *mdParser) walkList(n *xhtml.Node, indent int, ordered bool, quote bool) {
	num := 1
	if ordered {
		if raw := mdAttr(n, "start"); raw != "" {
			_, _ = fmt.Sscanf(raw, "%d", &num)
			if num < 1 {
				num = 1
			}
		}
	}
	for li := n.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != xhtml.ElementNode || li.Data != "li" {
			continue
		}
		runs := p.listItemRuns(li)
		marker := "•"
		if ordered {
			marker = fmt.Sprintf("%d.", num)
			num++
		}
		if len(runs) > 0 && !runs[0].Break {
			t := runs[0].Text
			if strings.HasPrefix(t, "[x] ") || strings.HasPrefix(t, "[X] ") {
				runs[0].Text = strings.TrimPrefix(strings.TrimPrefix(t, "[x] "), "[X] ")
				marker = "☑"
			} else if strings.HasPrefix(t, "[ ] ") {
				runs[0].Text = strings.TrimPrefix(t, "[ ] ")
				marker = "☐"
			}
		}
		if len(runs) > 0 {
			p.addBlock(mdBlock{Kind: mdListItem, Runs: runs, Marker: marker}, indent, quote)
		}
		for c := li.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.ElementNode && (c.Data == "ul" || c.Data == "ol") {
				p.walkList(c, indent+1, c.Data == "ol", quote)
			}
		}
	}
}

func (p *mdParser) listItemRuns(li *xhtml.Node) []mdRun {
	var out []mdRun
	for c := li.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && (c.Data == "ul" || c.Data == "ol") {
			continue
		}
		if c.Type == xhtml.ElementNode && (c.Data == "p" || c.Data == "div") {
			p.childrenInline(c, mdInlineState{}, &out)
			continue
		}
		p.collectInline(c, mdInlineState{}, &out)
	}
	return out
}

func (p *mdParser) walkTable(table *xhtml.Node, indent int, quote bool) {
	var walkRows func(*xhtml.Node)
	walkRows = func(n *xhtml.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != xhtml.ElementNode {
				continue
			}
			switch c.Data {
			case "tr":
				var runs []mdRun
				header := false
				cellCount := 0
				for cell := c.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type != xhtml.ElementNode || (cell.Data != "th" && cell.Data != "td") {
						continue
					}
					if cellCount > 0 {
						runs = append(runs, mdRun{Text: "  │  ", Color: uiColBorderStrong, HasColor: true})
					}
					if cell.Data == "th" {
						header = true
					}
					cellRuns := p.inlineChildren(cell, mdInlineState{})
					if cell.Data == "th" {
						for i := range cellRuns {
							cellRuns[i].Bold = true
						}
					}
					runs = append(runs, cellRuns...)
					cellCount++
				}
				p.addBlock(mdBlock{Kind: mdTableRow, Runs: runs, Header: header}, indent, quote)
			case "thead", "tbody", "tfoot":
				walkRows(c)
			}
		}
	}
	walkRows(table)
}

func (p *mdParser) walkDefinitionList(dl *xhtml.Node, indent int, quote bool) {
	for c := dl.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode {
			continue
		}
		switch c.Data {
		case "dt":
			runs := p.inlineChildren(c, mdInlineState{})
			for i := range runs {
				runs[i].Bold = true
			}
			p.addBlock(mdBlock{Kind: mdParagraph, Runs: runs}, indent, quote)
		case "dd":
			p.addBlock(mdBlock{Kind: mdParagraph, Runs: p.inlineChildren(c, mdInlineState{})}, indent+1, quote)
		}
	}
}

// ---- 自绘 Markdown 控件 ----

type mdDrawRun struct {
	Text        string
	Font        *walk.Font
	Color       walk.Color
	Link        string
	Width       int
	Superscript bool
	Subscript   bool
}

type mdDrawLine struct {
	Runs []mdDrawRun
	X, Y int
	H    int
	Rule bool
}

type mdLinkRegion struct {
	Rect walk.Rectangle
	URL  string
}

type mdBox struct {
	Rect       walk.Rectangle
	Fill       walk.Color
	HasFill    bool
	LeftBar    walk.Color
	HasLeftBar bool
}

type mdLayout struct {
	Width     int
	DPI       int
	Height    int
	MaxScroll int
	Lines     []mdDrawLine
	Links     []mdLinkRegion
	Boxes     []mdBox
}

type uiMarkdownView struct {
	cw         *walk.CustomWidget
	text       string
	blocks     []mdBlock
	baseURL    string
	layout     *mdLayout
	dirty      bool
	scroll     int
	maxScroll  int
	wheelBound bool
	height     int
	hAlignLeft int
	// autoHeight 为 true 时：最小高度为创建时传入的高度，最大高度跟随
	// 当前宽度下内容实际需要的高度。父布局按内容分配空间，短内容不会
	// 留下一大片空白，长内容仍可在视图内滚动。
	autoHeight bool
	// fillRemaining 为 true 时取消最大高度，由父布局把剩余空间全部交给它。
	// 用于「还没有回答」的提问正文：此时没有回答区来承接剩余高度。
	fillRemaining bool
	// onFit 在自适应高度测量完成后回调，供页面按内容是否需要额外空间调整布局权重。
	onFit func(height, minHeight int)
	// 卡片外观：背景、描边、圆角与内边距（内边距为 96 DPI 下的像素）。
	// 默认全为零，保持原来的白底无内边距样式。
	cardColor  walk.Color
	cardBorder walk.Color
	cardRadius int
	padLeft    int
	padRight   int
	padTop     int
	padBottom  int
}

func newUIMarkdownView(height int) *uiMarkdownView {
	return &uiMarkdownView{height: height, dirty: true}
}

func (v *uiMarkdownView) SetAutoHeight(on bool) {
	v.autoHeight = on
	if on {
		v.fitHeightToContent()
	}
}

// SetCardStyle 让视图以圆角卡片方式绘制，并给正文四周留出内边距。
// 必须在 widget() 之前调用；背景与描边同时作用于滚动区域。
func (v *uiMarkdownView) SetCardStyle(background, border walk.Color, radius, padX, padY int) {
	v.cardColor = background
	v.cardBorder = border
	v.cardRadius = radius
	v.padLeft, v.padRight = padX, padX
	v.padTop, v.padBottom = padY, padY
	v.layout = nil
	v.dirty = true
}

func (v *uiMarkdownView) widget() declarative.CustomWidget {
	w := declarative.CustomWidget{
		AssignTo:            &v.cw,
		MinSize:             declarative.Size{Height: v.height},
		InvalidatesOnResize: true,
		PaintPixels:         v.paintPixels,
		OnMouseDown:         v.onMouseDown,
	}
	if v.autoHeight || v.fillRemaining {
		w.OnSizeChanged = func() { v.fitHeightToContent() }
	} else {
		w.MaxSize = declarative.Size{Height: v.height}
	}
	return w
}

// SetFillRemaining 让视图占满父布局交给它的全部剩余高度（如有），
// 或者在关闭后恢复为按内容自适应高度。
func (v *uiMarkdownView) SetFillRemaining(fill bool) {
	if v.fillRemaining == fill {
		return
	}
	v.fillRemaining = fill
	if v.cw == nil {
		return
	}
	if fill {
		minH := walk.IntFrom96DPI(v.height, v.cw.DPI())
		_ = v.cw.SetMinMaxSizePixels(walk.Size{Height: minH}, walk.Size{})
		return
	}
	v.fitHeightToContent()
}

// fitHeightToContent 根据当前宽度重新测量内容高度，并更新视图的最大高度。
// 最大高度随内容收缩，父布局才能把多余空间让给另一侧（回答或编辑区）。
func (v *uiMarkdownView) fitHeightToContent() {
	if !v.autoHeight || v.fillRemaining || v.cw == nil {
		return
	}
	width := v.cw.ClientBoundsPixels().Width
	if width <= 0 {
		return
	}
	initUIThemeFonts()
	canvas, err := v.cw.CreateCanvas()
	if err != nil {
		return
	}
	v.ensureLayout(canvas, width)
	canvas.Dispose()
	if v.layout == nil {
		return
	}
	h := v.layout.Height
	minH := walk.IntFrom96DPI(v.height, v.cw.DPI())
	if h < minH {
		h = minH
	}
	if v.onFit != nil {
		v.onFit(h, minH)
	}
	if v.cw.MaxSizePixels().Height == h {
		return
	}
	_ = v.cw.SetMinMaxSizePixels(walk.Size{Height: minH}, walk.Size{Height: h})
}

func (v *uiMarkdownView) SetText(text string) {
	v.text = text
	v.blocks = parseMarkdownBlocks(text, v.baseURL)
	v.layout = nil
	v.scroll = 0
	v.maxScroll = 0
	v.dirty = true
	if v.cw != nil {
		v.bindWheel()
		_ = v.cw.Invalidate()
	}
	v.fitHeightToContent()
}

func (v *uiMarkdownView) SetBaseURL(base string) {
	if v.baseURL == base {
		return
	}
	v.baseURL = base
	v.blocks = parseMarkdownBlocks(v.text, v.baseURL)
	v.layout = nil
	v.dirty = true
	if v.cw != nil {
		_ = v.cw.Invalidate()
	}
}

func (v *uiMarkdownView) bindWheel() {
	if v.wheelBound || v.cw == nil {
		return
	}
	v.wheelBound = true
	style := win.GetWindowLong(v.cw.Handle(), win.GWL_STYLE)
	win.SetWindowLong(v.cw.Handle(), win.GWL_STYLE, style|win.WS_TABSTOP)
	v.cw.MouseWheel().Attach(func(_, _ int, button walk.MouseButton) {
		delta := walk.MouseWheelEventDelta(button)
		if delta == 0 {
			return
		}
		dpi := v.cw.DPI()
		step := walk.IntFrom96DPI(54, dpi)
		v.scroll -= delta * step / 120
		v.clampScroll()
		_ = v.cw.Invalidate()
	})
}

func (v *uiMarkdownView) clampScroll() {
	if v.maxScroll < 0 {
		v.maxScroll = 0
	}
	if v.scroll < 0 {
		v.scroll = 0
	}
	if v.scroll > v.maxScroll {
		v.scroll = v.maxScroll
	}
}

func (v *uiMarkdownView) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || v.cw == nil || v.layout == nil {
		return
	}
	for _, l := range v.layout.Links {
		r := l.Rect
		r.Y -= v.scroll
		if uiPointInRect(x, y, r) {
			openURLs([]string{l.URL})
			return
		}
	}
	_ = v.cw.SetFocus()
}

func (v *uiMarkdownView) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	bg := v.cardColor
	if bg == 0 {
		bg = uiColSurface
	}
	dpi := canvas.DPI()
	px := func(n int) int { return walk.IntFrom96DPI(n, dpi) }
	if v.cardRadius > 0 {
		_ = uiFillRoundRect(canvas, bg, bounds, px(v.cardRadius))
		if v.cardBorder != 0 {
			_ = uiStrokeRoundRect(canvas, v.cardBorder, walk.Rectangle{X: bounds.X, Y: bounds.Y, Width: bounds.Width - 1, Height: bounds.Height - 1}, px(v.cardRadius))
		}
	} else {
		_ = uiFillRect(canvas, bg, bounds)
	}
	if v.cw == nil {
		return nil
	}
	v.ensureLayout(canvas, bounds.Width)
	if v.layout == nil {
		return nil
	}
	v.maxScroll = v.layout.Height - bounds.Height
	v.clampScroll()
	for _, box := range v.layout.Boxes {
		r := box.Rect
		r.Y += bounds.Y - v.scroll
		if r.Y+r.Height < bounds.Y || r.Y > bounds.Y+bounds.Height {
			continue
		}
		if box.HasFill {
			_ = uiFillRoundRect(canvas, box.Fill, r, px(5))
		}
		if box.HasLeftBar {
			bar := walk.Rectangle{X: r.X, Y: r.Y, Width: px(3), Height: r.Height}
			_ = uiFillRoundRect(canvas, box.LeftBar, bar, px(1))
		}
	}
	for _, line := range v.layout.Lines {
		y := line.Y + bounds.Y - v.scroll
		if y+line.H < bounds.Y || y > bounds.Y+bounds.Height {
			continue
		}
		if line.Rule {
			_ = uiDrawLine(canvas, uiColBorder, bounds.X+line.X, y+line.H/2, bounds.X+bounds.Width-px(18)-px(v.padRight), y+line.H/2)
			continue
		}
		x := bounds.X + line.X
		for _, run := range line.Runs {
			if run.Text == "" {
				x += run.Width
				continue
			}
			ry := y
			if run.Superscript {
				ry -= px(5)
			} else if run.Subscript {
				ry += px(4)
			}
			rect := walk.Rectangle{X: x, Y: ry, Width: run.Width + px(2), Height: line.H}
			_ = canvas.DrawTextPixels(run.Text, run.Font, run.Color, rect, walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
			x += run.Width
		}
	}
	if v.maxScroll > 0 {
		trackX := bounds.X + bounds.Width - px(7)
		trackY := bounds.Y + px(2)
		trackH := bounds.Height - px(4)
		if trackH < px(8) {
			return nil
		}
		_ = uiFillRoundRect(canvas, uiColSurface2, walk.Rectangle{X: trackX, Y: trackY, Width: px(4), Height: trackH}, px(2))
		thumbH := trackH * bounds.Height / v.layout.Height
		if thumbH < px(24) {
			thumbH = px(24)
		}
		if thumbH > trackH {
			thumbH = trackH
		}
		denom := v.layout.Height - bounds.Height
		thumbY := trackY
		if denom > 0 {
			thumbY += (trackH - thumbH) * v.scroll / denom
		}
		_ = uiFillRoundRect(canvas, uiColBorderStrong, walk.Rectangle{X: trackX, Y: thumbY, Width: px(4), Height: thumbH}, px(2))
	}
	return nil
}

func (v *uiMarkdownView) ensureLayout(canvas *walk.Canvas, width int) {
	dpi := canvas.DPI()
	if !v.dirty && v.layout != nil && v.layout.Width == width && v.layout.DPI == dpi {
		return
	}
	v.layout = layoutMarkdown(canvas, width, dpi, v.blocks,
		walk.IntFrom96DPI(v.padLeft, dpi), walk.IntFrom96DPI(v.padTop, dpi),
		walk.IntFrom96DPI(v.padRight, dpi), walk.IntFrom96DPI(v.padBottom, dpi))
	v.dirty = false
}

type mdFontKey struct {
	family                          string
	pointSize                       int
	bold, italic, underline, strike bool
}

var (
	mdFontsMu sync.Mutex
	mdFonts   = map[mdFontKey]*walk.Font{}
)

func mdFont(family string, point int, bold, italic, underline, strike bool) *walk.Font {
	if family == "" {
		family = uiFontFamily
	}
	key := mdFontKey{family: family, pointSize: point, bold: bold, italic: italic, underline: underline, strike: strike}
	mdFontsMu.Lock()
	defer mdFontsMu.Unlock()
	if f, ok := mdFonts[key]; ok {
		return f
	}
	style := walk.FontStyle(0)
	if bold {
		style |= walk.FontBold
	}
	if italic {
		style |= walk.FontItalic
	}
	if underline {
		style |= walk.FontUnderline
	}
	if strike {
		style |= walk.FontStrikeOut
	}
	f, _ := walk.NewFont(family, point, style)
	mdFonts[key] = f
	return f
}

func mdRunFont(r mdRun, heading int, quote bool, codeBlock bool) *walk.Font {
	size := 10
	bold := r.Bold
	if r.Code || codeBlock {
		family := "Consolas"
		if codeBlock {
			size = 10
		} else {
			size = 9
		}
		return mdFont(family, size, bold, r.Italic, r.Underline, r.Strike)
	}
	if heading > 0 {
		switch heading {
		case 1:
			size, bold = 18, true
		case 2:
			size, bold = 15, true
		case 3:
			size, bold = 13, true
		case 4:
			size, bold = 11, true
		default:
			size, bold = 10, true
		}
	}
	if r.Superscript || r.Subscript {
		size -= 2
		if size < 7 {
			size = 7
		}
	}
	return mdFont(uiFontFamily, size, bold, r.Italic, r.Underline, r.Strike)
}

func mdRunColor(r mdRun, quote bool) walk.Color {
	if r.HasColor {
		return r.Color
	}
	if r.Link != "" {
		return uiColAccentText
	}
	if r.Code {
		return walk.RGB(131, 50, 26)
	}
	if quote {
		return uiColSecondary
	}
	return uiColText
}

func mdHeadingHeight(level int) int {
	switch level {
	case 1:
		return 32
	case 2:
		return 27
	case 3:
		return 24
	case 4:
		return 23
	default:
		return 22
	}
}

func mdSplitUnits(s string) []string {
	var out []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsSpace(r) {
			flush()
			if len(out) == 0 || out[len(out)-1] != " " {
				out = append(out, " ")
			}
			continue
		}
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			word.WriteRune(r)
			continue
		}
		flush()
		out = append(out, string(r))
	}
	flush()
	return out
}

func mdAppendRun(runs []mdDrawRun, text string, width int, base mdDrawRun) []mdDrawRun {
	if text == "" || width <= 0 {
		return runs
	}
	if len(runs) > 0 {
		last := &runs[len(runs)-1]
		if last.Font == base.Font && last.Color == base.Color && last.Link == base.Link &&
			last.Superscript == base.Superscript && last.Subscript == base.Subscript {
			last.Text += text
			last.Width += width
			return runs
		}
	}
	base.Text = text
	base.Width = width
	return append(runs, base)
}

type mdWrapParams struct {
	firstX, nextX, right, lineH, heading int
	quote, codeBlock                     bool
}

func mdWrapInline(canvas *walk.Canvas, runs []mdRun, p mdWrapParams) []mdDrawLine {
	var lines []mdDrawLine
	first := true
	xForLine := func() int {
		if first {
			return p.firstX
		}
		return p.nextX
	}
	var cur []mdDrawRun
	curW := 0
	flush := func(force bool) {
		if len(cur) == 0 && !force {
			return
		}
		// 去掉行尾多余空格。
		for len(cur) > 0 {
			last := &cur[len(cur)-1]
			trimmed := strings.TrimRight(last.Text, " ")
			if trimmed == last.Text {
				break
			}
			if trimmed == "" {
				cur = cur[:len(cur)-1]
				continue
			}
			// 重新测量裁掉尾部空格后的宽度，避免 width 与文本不一致。
			removed := len(last.Text) - len(trimmed)
			_ = removed
			last.Text = trimmed
			last.Width = uiTextWidth(canvas, trimmed, last.Font)
			break
		}
		lines = append(lines, mdDrawLine{Runs: cur, X: xForLine(), H: p.lineH})
		cur = nil
		curW = 0
		first = false
	}
	for _, r := range runs {
		if r.Break {
			flush(true)
			continue
		}
		if r.Text == "" {
			continue
		}
		base := mdDrawRun{Font: mdRunFont(r, p.heading, p.quote, p.codeBlock), Color: mdRunColor(r, p.quote), Link: r.Link,
			Superscript: r.Superscript, Subscript: r.Subscript}
		for _, unit := range mdSplitUnits(r.Text) {
			if unit == " " && curW == 0 {
				continue
			}
			uw := uiTextWidth(canvas, unit, base.Font)
			maxW := p.right - xForLine()
			if curW > 0 && curW+uw > maxW {
				flush(false)
				if unit == " " {
					continue
				}
				maxW = p.right - xForLine()
			}
			if uw > maxW && maxW > 0 {
				// 超长英文单词/URL 按字符断行，保证窄面板里不溢出。
				for _, rr := range unit {
					part := string(rr)
					pw := uiTextWidth(canvas, part, base.Font)
					if curW > 0 && curW+pw > p.right-xForLine() {
						flush(false)
					}
					cur = mdAppendRun(cur, part, pw, base)
					curW += pw
				}
				continue
			}
			cur = mdAppendRun(cur, unit, uw, base)
			curW += uw
		}
	}
	flush(false)
	return lines
}

func mdShiftLines(lines []mdDrawLine, y int) {
	for i := range lines {
		lines[i].Y = y
		y += lines[i].H
	}
}

func layoutMarkdown(canvas *walk.Canvas, width, dpi int, blocks []mdBlock, padLeft, padTop, padRight, padBottom int) *mdLayout {
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	l := &mdLayout{Width: width, DPI: dpi}
	left := padLeft
	right := width - px(10) - padRight
	y := padTop
	appendLinks := func(lines []mdDrawLine) {
		for _, line := range lines {
			x := line.X
			for _, run := range line.Runs {
				if run.Link != "" {
					l.Links = append(l.Links, mdLinkRegion{Rect: walk.Rectangle{X: x, Y: line.Y, Width: run.Width, Height: line.H}, URL: run.Link})
				}
				x += run.Width
			}
		}
	}
	for i, b := range blocks {
		switch b.Kind {
		case mdHeading:
			lineH := px(mdHeadingHeight(b.Level))
			if y > padTop {
				y += px(5)
			}
			lines := mdWrapInline(canvas, b.Runs, mdWrapParams{firstX: left + b.Indent*px(18), nextX: left + b.Indent*px(18), right: right,
				lineH: lineH, heading: b.Level, quote: b.Quote})
			mdShiftLines(lines, y)
			l.Lines = append(l.Lines, lines...)
			appendLinks(lines)
			y += len(lines) * lineH
			if len(lines) > 0 {
				y += px(4)
			}
		case mdParagraph, mdTableRow:
			lineH := px(22)
			if b.Kind == mdTableRow {
				lineH = px(21)
			}
			startY := y
			indentX := left + b.Indent*px(18)
			textX := indentX
			if b.Quote {
				textX += px(13)
			}
			fixedRuns := append([]mdRun(nil), b.Runs...)
			for j := range fixedRuns {
				if b.Kind == mdTableRow && b.Header {
					fixedRuns[j].Bold = true
				}
			}
			lines := mdWrapInline(canvas, fixedRuns, mdWrapParams{firstX: textX, nextX: textX, right: right,
				lineH: lineH, heading: 0, quote: b.Quote})
			mdShiftLines(lines, y)
			if b.Quote && len(lines) > 0 {
				shift := px(4)
				for j := range lines {
					lines[j].Y += shift
				}
				box := walk.Rectangle{X: indentX, Y: y, Width: right - indentX, Height: len(lines)*lineH + px(8)}
				l.Boxes = append(l.Boxes, mdBox{Rect: box, Fill: uiColSurface2, HasFill: true, LeftBar: uiColAccentMark, HasLeftBar: true})
				y += px(8)
			}
			l.Lines = append(l.Lines, lines...)
			appendLinks(lines)
			y = startY + len(lines)*lineH
			if b.Quote && len(lines) > 0 {
				y += px(8)
			}
			if len(lines) == 0 && b.Kind == mdTableRow {
				return l
			}
			if b.Kind == mdTableRow {
				y += px(2)
			} else {
				y += px(5)
			}
		case mdListItem:
			lineH := px(22)
			indentX := left + b.Indent*px(18) + px(2)
			marker := b.Marker
			if marker != "" {
				marker += "  "
			}
			markerW := uiTextWidth(canvas, marker, uiBodyFont)
			textX := indentX + markerW
			runs := append([]mdRun{{Text: marker, Color: uiColSecondary, HasColor: true}}, b.Runs...)
			startY := y
			lines := mdWrapInline(canvas, runs, mdWrapParams{firstX: indentX, nextX: textX, right: right,
				lineH: lineH, heading: 0, quote: b.Quote})
			// 第一行的 marker 位于 firstX；其余行由 nextX 悬挂缩进。
			mdShiftLines(lines, y)
			if b.Quote && len(lines) > 0 {
				shift := px(4)
				for j := range lines {
					lines[j].Y += shift
				}
				box := walk.Rectangle{X: indentX, Y: y, Width: right - indentX, Height: len(lines)*lineH + px(8)}
				l.Boxes = append(l.Boxes, mdBox{Rect: box, Fill: uiColSurface2, HasFill: true, LeftBar: uiColAccentMark, HasLeftBar: true})
				y += px(8)
			}
			l.Lines = append(l.Lines, lines...)
			appendLinks(lines)
			y = startY + len(lines)*lineH
			if b.Quote && len(lines) > 0 {
				y += px(8)
			}
			y += px(2)
		case mdCode:
			code := strings.ReplaceAll(strings.ReplaceAll(b.Code, "\r\n", "\n"), "\r", "\n")
			codeLines := strings.Split(code, "\n")
			indentX := left + b.Indent*px(18)
			boxX := indentX
			padding := px(8)
			lineH := px(20)
			textX := boxX + padding
			var all []mdDrawLine
			for _, cl := range codeLines {
				if cl == "" {
					all = append(all, mdDrawLine{X: textX, H: lineH})
					continue
				}
				wrapped := mdWrapInline(canvas, []mdRun{{Text: cl, Code: true}}, mdWrapParams{firstX: textX, nextX: textX, right: right - padding,
					lineH: lineH, codeBlock: true})
				all = append(all, wrapped...)
			}
			startY := y
			mdShiftLines(all, y+padding)
			boxH := len(all)*lineH + padding*2
			l.Boxes = append(l.Boxes, mdBox{Rect: walk.Rectangle{X: boxX, Y: startY, Width: right - boxX - px(2), Height: boxH}, Fill: uiColSurface2, HasFill: true})
			l.Lines = append(l.Lines, all...)
			appendLinks(all)
			y = startY + boxH + px(6)
		case mdHorizontalRule:
			l.Lines = append(l.Lines, mdDrawLine{X: left, Y: y + px(5), H: px(12), Rule: true})
			y += px(16)
		}
		// 连续列表项之间留白已由上面的逻辑处理。
		_ = i
	}
	l.Height = y + padBottom
	if l.Height < 0 {
		l.Height = 0
	}
	return l
}
