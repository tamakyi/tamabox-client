//go:build windows

package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// ---- 自绘列表 ----

type uiChipTone int

const (
	uiChipNeutral uiChipTone = iota
	uiChipAccent
	uiChipSuccess
	uiChipWarn
	uiChipDanger
	uiChipInk
)

type uiChip struct {
	Text string
	Tone uiChipTone
}

type uiListItem struct {
	Kicker           string
	Title            string
	Subtitle         string
	Trailing         string
	Chips            []uiChip
	Emphasize        bool
	SubtitleIsAnswer bool
}

// uiList 是替代原生表格的轻量卡片列表：无列头、大字号主内容、浅色语义标签。
// 保留 CurrentIndex / SetCurrentIndex / EnsureItemVisible / CurrentIndexChanged，
// 页面里的选择逻辑无需重写。
type uiList struct {
	cw         *walk.CustomWidget
	items      []uiListItem
	selected   int
	hover      int
	scroll     int
	rowHeight  int
	emptyText  string
	changed    walk.EventPublisher
	wheelBound bool
	scrollDrag bool
	lastW      int
	lastH      int
}

func newUIList(rowHeight int, emptyText string) *uiList {
	return &uiList{selected: -1, hover: -1, rowHeight: rowHeight, emptyText: emptyText}
}

func (l *uiList) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &l.cw,
		StretchFactor:       1,
		MinSize:             declarative.Size{Width: 220, Height: 140},
		InvalidatesOnResize: true,
		PaintPixels:         l.paintPixels,
		OnMouseDown:         l.onMouseDown,
		OnMouseMove:         l.onMouseMove,
		OnMouseUp:           l.onMouseUp,
		OnKeyDown:           l.onKeyDown,
	}
}

func (l *uiList) CurrentIndexChanged() *walk.Event { return l.changed.Event() }
func (l *uiList) CurrentIndex() int                { return l.selected }

func (l *uiList) SetItems(items []uiListItem) {
	l.items = append([]uiListItem(nil), items...)
	// 与原生表格重置行集后的行为一致：清空选中，由页面按 ID/Token 重新定位。
	// 这样筛选后不会把旧详情高亮到另一个条目上。
	l.selected = -1
	l.hover = -1
	l.scroll = 0
	l.clampScroll()
	l.invalidate()
}

func (l *uiList) SetCurrentIndex(index int) error {
	if index < -1 || index >= len(l.items) {
		return errors.New("list index out of range")
	}
	if l.selected == index {
		return nil
	}
	l.selected = index
	l.EnsureItemVisible(index)
	l.invalidate()
	l.changed.Publish()
	return nil
}

func (l *uiList) EnsureItemVisible(index int) {
	if index < 0 || l.lastH <= 0 || l.cw == nil {
		return
	}
	dpi := l.cw.DPI()
	rowH := walk.IntFrom96DPI(l.rowHeight, dpi)
	pad := walk.IntFrom96DPI(8, dpi)
	top := pad + index*rowH
	bottom := top + rowH
	if top-pad < l.scroll {
		l.scroll = top - pad
	} else if bottom+pad > l.scroll+l.lastH {
		l.scroll = bottom + pad - l.lastH
	}
	l.clampScroll()
}

func (l *uiList) totalHeightPx() int {
	dpi := 96
	if l.cw != nil {
		dpi = l.cw.DPI()
	}
	return len(l.items) * walk.IntFrom96DPI(l.rowHeight, dpi)
}

func (l *uiList) clampScroll() {
	if l.lastH <= 0 {
		return
	}
	dpi := 96
	if l.cw != nil {
		dpi = l.cw.DPI()
	}
	pad := walk.IntFrom96DPI(8, dpi)
	viewH := l.lastH - pad*2
	maxScroll := l.totalHeightPx() - viewH
	if maxScroll < 0 {
		maxScroll = 0
	}
	if l.scroll > maxScroll {
		l.scroll = maxScroll
	}
	if l.scroll < 0 {
		l.scroll = 0
	}
}

func (l *uiList) invalidate() {
	if l.cw != nil {
		_ = l.cw.Invalidate()
	}
}

func (l *uiList) bindWheel() {
	if l.wheelBound || l.cw == nil {
		return
	}
	l.wheelBound = true
	style := win.GetWindowLong(l.cw.Handle(), win.GWL_STYLE)
	win.SetWindowLong(l.cw.Handle(), win.GWL_STYLE, style|win.WS_TABSTOP)
	l.cw.MouseWheel().Attach(func(_, _ int, button walk.MouseButton) {
		delta := walk.MouseWheelEventDelta(button)
		if delta == 0 {
			return
		}
		dpi := l.cw.DPI()
		step := walk.IntFrom96DPI(l.rowHeight*2, dpi)
		l.scroll -= delta * step / 120
		l.clampScroll()
		l.invalidate()
	})
}

func (l *uiList) itemIndexAt(x, y int) int {
	if l.cw == nil || len(l.items) == 0 {
		return -1
	}
	dpi := l.cw.DPI()
	pad := walk.IntFrom96DPI(8, dpi)
	rowH := walk.IntFrom96DPI(l.rowHeight, dpi)
	cy := y + l.scroll - pad
	if x < 0 || y < pad || cy < 0 {
		return -1
	}
	idx := cy / rowH
	if idx < 0 || idx >= len(l.items) {
		return -1
	}
	return idx
}

func (l *uiList) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || l.cw == nil || !l.cw.Enabled() {
		return
	}
	if l.cw != nil {
		_ = l.cw.SetFocus()
	}
	if dx, dy, ok := l.scrollThumbAt(x, y); ok {
		_ = dx
		_ = dy
		l.scrollDrag = true
		win.SetCapture(l.cw.Handle())
		l.scrollToThumb(y)
		return
	}
	idx := l.itemIndexAt(x, y)
	if idx < 0 {
		return
	}
	_ = l.SetCurrentIndex(idx)
}

func (l *uiList) onMouseMove(x, y int, _ walk.MouseButton) {
	if l.scrollDrag {
		l.scrollToThumb(y)
		return
	}
	idx := l.itemIndexAt(x, y)
	if idx == l.hover {
		return
	}
	l.hover = idx
	l.invalidate()
}

func (l *uiList) onMouseUp(_, _ int, _ walk.MouseButton) {
	if !l.scrollDrag {
		return
	}
	l.scrollDrag = false
	if l.cw != nil {
		win.ReleaseCapture()
	}
}

// scrollThumbAt 返回滚动条是否可拖动以及当前是否点在滚动条热区内。
func (l *uiList) scrollThumbAt(x, y int) (int, int, bool) {
	if l.cw == nil {
		return 0, 0, false
	}
	dpi := l.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := l.cw.ClientBoundsPixels()
	pad := px(8)
	viewH := bounds.Height - pad*2
	total := len(l.items) * px(l.rowHeight)
	if total <= viewH || x < bounds.Width-px(18) {
		return 0, 0, false
	}
	if y < pad || y > bounds.Height-pad {
		return 0, 0, false
	}
	return x, y, true
}

func (l *uiList) scrollToThumb(y int) {
	dpi := l.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := l.cw.ClientBoundsPixels()
	pad := px(8)
	trackY := pad + px(4)
	trackH := bounds.Height - pad*2 - px(8)
	total := len(l.items) * px(l.rowHeight)
	viewH := bounds.Height - pad*2
	thumbH := trackH * viewH / total
	if thumbH < px(28) {
		thumbH = px(28)
	}
	maxScroll := total - viewH
	if maxScroll <= 0 || trackH <= thumbH {
		return
	}
	thumbY := y - thumbH/2
	if thumbY < trackY {
		thumbY = trackY
	}
	if thumbY > trackY+trackH-thumbH {
		thumbY = trackY + trackH - thumbH
	}
	l.scroll = (thumbY - trackY) * maxScroll / (trackH - thumbH)
	l.clampScroll()
	l.invalidate()
}

func (l *uiList) onKeyDown(key walk.Key) {
	if len(l.items) == 0 {
		return
	}
	next := l.selected
	switch key {
	case walk.KeyUp:
		next--
	case walk.KeyDown:
		next++
	case walk.KeyHome:
		next = 0
	case walk.KeyEnd:
		next = len(l.items) - 1
	case walk.KeyPrior:
		next = l.selected - 6
	case walk.KeyNext:
		next = l.selected + 6
	default:
		return
	}
	if next < 0 {
		next = 0
	}
	if next >= len(l.items) {
		next = len(l.items) - 1
	}
	_ = l.SetCurrentIndex(next)
}

func uiChipColors(tone uiChipTone) (bg, fg walk.Color) {
	switch tone {
	case uiChipAccent:
		return uiColAccentSoft, uiColAccentText
	case uiChipSuccess:
		return uiColSuccessSoft, uiColSuccess
	case uiChipWarn:
		return uiColWarnSoft, uiColWarn
	case uiChipDanger:
		return uiColDangerSoft, uiColDanger
	case uiChipInk:
		return uiColText, uiColSurface
	default:
		return uiColSurface2, uiColSecondary
	}
}

func (l *uiList) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if l.cw == nil {
		return nil
	}
	l.bindWheel()
	dpi := l.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := l.cw.ClientBoundsPixels()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	l.lastW, l.lastH = bounds.Width, bounds.Height
	l.clampScroll()

	// 白纸卡片：12px 圆角 + 发丝边线。
	_ = uiFillRoundRect(canvas, uiColSurface, bounds, px(12))
	_ = uiStrokeRoundRect(canvas, uiColBorder, walk.Rectangle{X: bounds.X, Y: bounds.Y, Width: bounds.Width - 1, Height: bounds.Height - 1}, px(12))

	pad := px(8)
	rowH := px(l.rowHeight)
	if len(l.items) == 0 {
		_ = canvas.DrawTextPixels(l.emptyText, uiSmallTextFont, uiColMuted, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
		return nil
	}

	hdc := canvas.HDC()
	saved := win.SaveDC(hdc)
	win.IntersectClipRect(hdc, int32(bounds.X+px(2)), int32(bounds.Y+px(2)), int32(bounds.X+bounds.Width-px(2)), int32(bounds.Y+bounds.Height-px(2)))
	defer win.RestoreDC(hdc, saved)

	first := l.scroll / rowH
	if first < 0 {
		first = 0
	}
	last := (l.scroll + bounds.Height - pad) / rowH
	if last >= len(l.items) {
		last = len(l.items) - 1
	}
	for i := first; i <= last; i++ {
		it := l.items[i]
		rowTop := bounds.Y + pad + i*rowH - l.scroll
		rowRect := walk.Rectangle{X: bounds.X + px(6), Y: rowTop, Width: bounds.Width - px(12), Height: rowH}
		if i == l.selected {
			_ = uiFillRoundRect(canvas, uiColAccentSoft, rowRect, px(8))
			_ = uiFillRoundRect(canvas, uiColAccent, walk.Rectangle{X: rowRect.X + px(5), Y: rowTop + px(13), Width: px(2), Height: rowH - px(26)}, px(1))
		} else if i == l.hover {
			_ = uiFillRoundRect(canvas, uiColSurface2, rowRect, px(8))
		}

		left := bounds.X + px(22)
		right := bounds.X + bounds.Width - px(18)
		hasSub := i < len(l.items) && (it.Subtitle != "" || len(it.Chips) > 0)
		titleY := rowTop + px(10)
		if !hasSub {
			titleY = rowTop + (rowH-px(26))/2
		}

		rightBound := right
		if it.Trailing != "" {
			tw := uiTextWidth(canvas, it.Trailing, uiMicroFont)
			rightBound = right - tw - px(12)
			_ = canvas.DrawTextPixels(it.Trailing, uiMicroFont, uiColMuted,
				walk.Rectangle{X: right - tw - px(2), Y: titleY, Width: tw + px(4), Height: px(24)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
		}
		titleX := left
		if it.Kicker != "" {
			kw := uiTextWidth(canvas, it.Kicker, uiIndexFont)
			kickerColor := uiColMuted
			if it.Emphasize || i == l.selected {
				kickerColor = uiColAccent
			}
			_ = canvas.DrawTextPixels(it.Kicker, uiIndexFont, kickerColor,
				walk.Rectangle{X: left, Y: titleY + px(1), Width: px(58), Height: px(24)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
			titleX = left + px(48)
			if kw+px(14) > px(48) {
				// 长编号时至少给标题留出空间，编号本身限宽在 58px 内。
				titleX = left + px(48)
			}
		}
		titleFont := uiBodyFont
		titleColor := uiColSecondary
		if i == l.selected || it.Emphasize {
			titleFont = uiBodyStrongFont
			titleColor = uiColText
		}
		if titleX < rightBound-px(40) {
			_ = canvas.DrawTextPixels(it.Title, titleFont, titleColor,
				walk.Rectangle{X: titleX, Y: titleY, Width: rightBound - titleX, Height: px(26)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		}

		if hasSub {
			secondY := rowTop + px(38)
			if it.Subtitle != "" {
				subColor := uiColMuted
				subFont := uiSmallTextFont
				if it.SubtitleIsAnswer {
					subColor = uiColSecondary
				}
				_ = canvas.DrawTextPixels(it.Subtitle, subFont, subColor,
					walk.Rectangle{X: titleX, Y: secondY, Width: right - titleX, Height: px(24)},
					walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
			}
			chipX := titleX
			for _, ch := range it.Chips {
				if ch.Text == "" {
					continue
				}
				tw := uiTextWidth(canvas, ch.Text, uiMicroBoldFont)
				cw := tw + px(13)
				if chipX+cw > right-px(4) {
					break
				}
				bg, fg := uiChipColors(ch.Tone)
				chipRect := walk.Rectangle{X: chipX, Y: secondY + px(1), Width: cw, Height: px(20)}
				_ = uiFillRoundRect(canvas, bg, chipRect, px(5))
				_ = canvas.DrawTextPixels(ch.Text, uiMicroBoldFont, fg, chipRect,
					walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
				chipX += cw + px(6)
			}
		}
		if i < len(l.items)-1 {
			_ = uiDrawLine(canvas, uiColBorder, left, rowTop+rowH-px(1), right, rowTop+rowH-px(1))
		}
	}

	// 仅在内容溢出时画一条细滚动条。
	total := len(l.items) * rowH
	viewH := bounds.Height - pad*2
	if total > viewH {
		trackX := bounds.X + bounds.Width - px(11)
		trackY := bounds.Y + pad + px(4)
		trackH := viewH - px(8)
		thumbH := trackH * viewH / total
		if thumbH < px(28) {
			thumbH = px(28)
		}
		maxScroll := total - viewH
		thumbY := trackY
		if maxScroll > 0 {
			thumbY += (trackH - thumbH) * l.scroll / maxScroll
		}
		_ = uiFillRoundRect(canvas, uiColSurface2, walk.Rectangle{X: trackX, Y: trackY, Width: px(4), Height: trackH}, px(2))
		_ = uiFillRoundRect(canvas, uiColBorderStrong, walk.Rectangle{X: trackX, Y: thumbY, Width: px(4), Height: thumbH}, px(2))
	}
	return nil
}

// ---- 自助侧栏 ----

// uiSidebar 把品牌、主导航、当前账号与两个轻动作收进一张自绘侧栏，
// 不再使用原生按钮和独立的小标签拼接底部区域。
type uiSidebar struct {
	cw          *walk.CustomWidget
	items       []string
	active      int
	hover       int
	footerHover int
	unread      int64
	account     string
	detail      string
	onSelect    func(int)
	onProfiles  func()
	onUpdate    func()
}

func newUISidebar(items []string, onSelect func(int)) *uiSidebar {
	return &uiSidebar{items: items, active: 0, hover: -1, footerHover: -1, account: "正在加载账号…", onSelect: onSelect}
}

func (s *uiSidebar) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &s.cw,
		StretchFactor:       1,
		MinSize:             declarative.Size{Width: 224, Height: 420},
		MaxSize:             declarative.Size{Width: 224},
		InvalidatesOnResize: true,
		PaintPixels:         s.paintPixels,
		OnMouseDown:         s.onMouseDown,
		OnMouseMove:         s.onMouseMove,
	}
}

func (s *uiSidebar) SetActive(idx int) {
	if idx < 0 || idx >= len(s.items) {
		return
	}
	s.active = idx
	s.invalidate()
}

func (s *uiSidebar) SetUnread(count int64) {
	if s.unread == count {
		return
	}
	s.unread = count
	s.invalidate()
}

func (s *uiSidebar) SetAccount(name, detail string) {
	s.account = name
	s.detail = detail
	s.invalidate()
}

func (s *uiSidebar) invalidate() {
	if s.cw != nil {
		_ = s.cw.Invalidate()
	}
}

func (s *uiSidebar) metrics() (dpi, navTop, itemH, footerTop, footerH int) {
	dpi = 96
	if s.cw != nil {
		dpi = s.cw.DPI()
	}
	navTop = walk.IntFrom96DPI(156, dpi)
	itemH = walk.IntFrom96DPI(44, dpi)
	footerH = walk.IntFrom96DPI(162, dpi)
	if s.cw != nil {
		h := s.cw.BoundsPixels().Height
		footerTop = h - footerH - walk.IntFrom96DPI(18, dpi)
	}
	return
}

func (s *uiSidebar) navIndexAt(x, y int) int {
	_, navTop, itemH, footerTop, _ := s.metrics()
	if y < navTop || y >= footerTop-walk.IntFrom96DPI(18, 96) {
		return -1
	}
	idx := (y - navTop) / itemH
	if idx < 0 || idx >= len(s.items) {
		return -1
	}
	return idx
}

func (s *uiSidebar) footerActionAt(x, y int) int {
	dpi := 96
	if s.cw != nil {
		dpi = s.cw.DPI()
	}
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	_, _, _, footerTop, footerH := s.metrics()
	if y < footerTop+px(82) || y > footerTop+footerH-px(10) {
		return -1
	}
	row := (y - (footerTop + px(82))) / px(30)
	if row == 0 {
		return 0
	}
	if row == 1 {
		return 1
	}
	return -1
}

func (s *uiSidebar) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || s.cw == nil || !s.cw.Enabled() {
		return
	}
	if idx := s.navIndexAt(x, y); idx >= 0 {
		s.SetActive(idx)
		if s.onSelect != nil {
			s.onSelect(idx)
		}
		return
	}
	switch s.footerActionAt(x, y) {
	case 0:
		if s.onProfiles != nil {
			s.onProfiles()
		}
	case 1:
		if s.onUpdate != nil {
			s.onUpdate()
		}
	}
}

func (s *uiSidebar) onMouseMove(x, y int, _ walk.MouseButton) {
	idx := s.navIndexAt(x, y)
	fa := s.footerActionAt(x, y)
	if idx == s.hover && fa == s.footerHover {
		return
	}
	s.hover, s.footerHover = idx, fa
	s.invalidate()
}

func (s *uiSidebar) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if s.cw == nil {
		return nil
	}
	dpi := s.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := s.cw.ClientBoundsPixels()
	w, h := bounds.Width, bounds.Height
	if w <= 0 || h <= 0 {
		return nil
	}
	_ = uiFillRect(canvas, uiColSidebar, bounds)
	_ = uiDrawLine(canvas, uiColBorder, w-1, 0, w-1, h)

	// 品牌区：短蓝线 + 编辑式字标 + 拉丁眉题。
	_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: px(24), Y: px(28), Width: px(26), Height: px(3)})
	_ = canvas.DrawTextPixels("狼的提问箱", uiBrandFont, uiColText,
		walk.Rectangle{X: px(24), Y: px(42), Width: w - px(44), Height: px(34)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	_ = canvas.DrawTextPixels("TAMABOX  /  DESKTOP", uiMicroBoldFont, uiColMuted,
		walk.Rectangle{X: px(25), Y: px(76), Width: w - px(44), Height: px(18)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	_ = uiDrawLine(canvas, uiColBorder, px(24), px(112), w-px(24), px(112))
	_ = canvas.DrawTextPixels("工作台", uiMicroBoldFont, uiColMuted,
		walk.Rectangle{X: px(26), Y: px(128), Width: w - px(48), Height: px(18)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)

	_, navTop, itemH, footerTop, footerH := s.metrics()
	for i, label := range s.items {
		rowTop := navTop + i*itemH
		row := walk.Rectangle{X: px(12), Y: rowTop + px(2), Width: w - px(24), Height: itemH - px(4)}
		if i == s.active {
			_ = uiFillRoundRect(canvas, uiColSurface, row, px(8))
			_ = uiStrokeRoundRect(canvas, uiColBorder, row, px(8))
			_ = uiFillRoundRect(canvas, uiColAccent, walk.Rectangle{X: row.X + px(6), Y: row.Y + px(12), Width: px(2), Height: row.Height - px(24)}, px(1))
		} else if i == s.hover {
			_ = uiFillRoundRect(canvas, uiColHover, row, px(8))
		}
		idxColor := uiColMuted
		if i == s.active {
			idxColor = uiColAccent
		}
		_ = canvas.DrawTextPixels(fmt.Sprintf("%02d", i+1), uiIndexFont, idxColor,
			walk.Rectangle{X: row.X + px(18), Y: row.Y, Width: px(26), Height: row.Height},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		font := uiBodyFont
		color := uiColSecondary
		if i == s.active {
			font, color = uiBodyStrongFont, uiColText
		}
		_ = canvas.DrawTextPixels(label, font, color,
			walk.Rectangle{X: row.X + px(48), Y: row.Y, Width: row.Width - px(100), Height: row.Height},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		if i == 0 && s.unread > 0 {
			badge := "99+"
			if s.unread <= 99 {
				badge = itoaInt64(s.unread)
			}
			bw := uiTextWidth(canvas, badge, uiBadgeFont) + px(12)
			if bw < px(22) {
				bw = px(22)
			}
			bh := px(18)
			br := walk.Rectangle{X: row.X + row.Width - bw - px(10), Y: row.Y + (row.Height-bh)/2, Width: bw, Height: bh}
			_ = uiFillRoundRect(canvas, uiColBadge, br, px(6))
			_ = canvas.DrawTextPixels(badge, uiBadgeFont, uiColSurface, br,
				walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		}
	}

	// 底部账号卡：白底、发丝边、圆角 12，与主站卡片同一层级。
	if footerTop < px(260) {
		return nil
	}
	card := walk.Rectangle{X: px(12), Y: footerTop, Width: w - px(24), Height: footerH}
	_ = uiFillRoundRect(canvas, uiColSurface, card, px(12))
	_ = uiStrokeRoundRect(canvas, uiColBorder, card, px(12))

	avatar := walk.Rectangle{X: card.X + px(12), Y: card.Y + px(14), Width: px(34), Height: px(34)}
	_ = canvas.FillEllipsePixels(mustUIBrush(uiColAccentSoft), avatar)
	initial := "…"
	if rs := []rune(strings.TrimSpace(s.account)); len(rs) > 0 {
		initial = string(rs[0])
	}
	_ = canvas.DrawTextPixels(initial, uiHeadingFont, uiColAccentText, avatar,
		walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
	nameX := card.X + px(54)
	nameW := card.Width - px(64)
	_ = canvas.DrawTextPixels(s.account, uiAccountFont, uiColText,
		walk.Rectangle{X: nameX, Y: card.Y + px(15), Width: nameW, Height: px(24)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	_ = canvas.DrawTextPixels(s.detail, uiMicroFont, uiColMuted,
		walk.Rectangle{X: nameX, Y: card.Y + px(36), Width: nameW, Height: px(22)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	_ = uiDrawLine(canvas, uiColBorder, card.X+px(14), card.Y+px(68), card.Right()-px(14), card.Y+px(68))

	actions := []struct {
		label string
		y     int
		hover bool
	}{
		{"站点管理", card.Y + px(84), s.footerHover == 0},
		{"检查更新", card.Y + px(114), s.footerHover == 1},
	}
	for _, a := range actions {
		if a.hover {
			_ = uiFillRoundRect(canvas, uiColSurface2, walk.Rectangle{X: card.X + px(8), Y: a.y - px(3), Width: card.Width - px(16), Height: px(28)}, px(6))
		}
		color := uiColSecondary
		font := uiSmallTextFont
		if a.hover {
			color, font = uiColAccentText, uiBodyStrongFont
		}
		_ = canvas.DrawTextPixels(a.label, font, color,
			walk.Rectangle{X: card.X + px(20), Y: a.y, Width: card.Width - px(36), Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	}
	return nil
}

// ---- 页眉 ----

type uiPageHeader struct {
	cw            *walk.CustomWidget
	title         string
	subtitle      string
	status        string
	page          int
	pageCount     int
	refreshHover  bool
	refreshBounds walk.Rectangle
	onRefresh     func()
}

func newUIPageHeader(onRefresh func()) *uiPageHeader {
	return &uiPageHeader{title: "提问箱", subtitle: "查看、筛选并回复提问", status: "就绪", pageCount: 6, onRefresh: onRefresh}
}

func (h *uiPageHeader) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &h.cw,
		MinSize:             declarative.Size{Width: 400, Height: 106},
		MaxSize:             declarative.Size{Height: 106},
		InvalidatesOnResize: true,
		PaintPixels:         h.paintPixels,
		OnMouseDown:         h.onMouseDown,
		OnMouseMove:         h.onMouseMove,
	}
}

func (h *uiPageHeader) SetPage(title, subtitle string, page int) {
	h.title, h.subtitle, h.page = title, subtitle, page
	h.invalidate()
}

func (h *uiPageHeader) SetStatus(text string) {
	if h.status == text {
		return
	}
	h.status = text
	h.invalidate()
}

func (h *uiPageHeader) invalidate() {
	if h.cw != nil {
		_ = h.cw.Invalidate()
	}
}

func (h *uiPageHeader) onMouseDown(x, y int, button walk.MouseButton) {
	if button == walk.LeftButton && uiPointInRect(x, y, h.refreshBounds) && h.onRefresh != nil {
		h.onRefresh()
	}
}

func (h *uiPageHeader) onMouseMove(x, y int, _ walk.MouseButton) {
	hover := uiPointInRect(x, y, h.refreshBounds)
	if hover == h.refreshHover {
		return
	}
	h.refreshHover = hover
	h.invalidate()
}

func (h *uiPageHeader) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if h.cw == nil {
		return nil
	}
	dpi := h.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := h.cw.ClientBoundsPixels()
	w, hh := bounds.Width, bounds.Height
	if w <= 0 || hh <= 0 {
		return nil
	}
	_ = uiFillRect(canvas, uiColBg, bounds)
	left := px(30)
	right := w - px(30)
	_ = uiDrawLine(canvas, uiColBorder, 0, hh-px(1), w, hh-px(1))

	eyebrow := fmt.Sprintf("%02d  /  %02d    WORKSPACE", h.page+1, h.pageCount)
	_ = canvas.DrawTextPixels(eyebrow, uiMicroBoldFont, uiColAccent,
		walk.Rectangle{X: left, Y: px(15), Width: w - px(60), Height: px(18)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	_ = canvas.DrawTextPixels(h.title, uiPageTitleFont, uiColText,
		walk.Rectangle{X: left - px(2), Y: px(34), Width: w - px(60), Height: px(42)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	_ = canvas.DrawTextPixels(h.subtitle, uiSmallTextFont, uiColMuted,
		walk.Rectangle{X: left, Y: px(77), Width: w - px(60), Height: px(22)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)

	refreshText := "刷新"
	rw := uiTextWidth(canvas, refreshText, uiBodyFont)
	refreshX := right - rw
	refreshY := px(77)
	h.refreshBounds = walk.Rectangle{X: refreshX - px(14), Y: refreshY - px(5), Width: rw + px(28), Height: px(30)}
	refreshColor := uiColSecondary
	if h.refreshHover {
		refreshColor = uiColAccent
	}
	_ = canvas.DrawTextPixels(refreshText, uiBodyFont, refreshColor,
		walk.Rectangle{X: refreshX, Y: refreshY, Width: rw + px(2), Height: px(22)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	_ = uiDrawLine(canvas, refreshColor, refreshX, refreshY+px(21), refreshX+rw, refreshY+px(21))

	status := h.status
	statusRight := refreshX - px(22)
	statusLeft := left + px(260)
	if statusLeft < statusRight-px(24) {
		_ = canvas.DrawTextPixels(status, uiSmallTextFont, uiColMuted,
			walk.Rectangle{X: statusLeft, Y: refreshY, Width: statusRight - statusLeft, Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextRight|walk.TextEndEllipsis)
	}
	return nil
}

// ---- 设置页内的二级导航 ----

type uiNav struct {
	cw         *walk.CustomWidget
	items      []string
	itemHeight int
	active     int
	hover      int
	onSelect   func(int)
}

func newUINav(items []string, _ bool, itemHeight int, onSelect func(int)) *uiNav {
	return &uiNav{items: items, itemHeight: itemHeight, active: 0, hover: -1, onSelect: onSelect}
}

func (n *uiNav) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &n.cw,
		StretchFactor:       1,
		MinSize:             declarative.Size{Width: 160, Height: 180},
		InvalidatesOnResize: true,
		PaintPixels:         n.paintPixels,
		OnMouseDown:         n.onMouseDown,
		OnMouseMove:         n.onMouseMove,
	}
}

func (n *uiNav) itemHeightPx() int {
	dpi := 96
	if n.cw != nil {
		dpi = n.cw.DPI()
	}
	return walk.IntFrom96DPI(n.itemHeight, dpi)
}

func (n *uiNav) indexAt(x, y int) int {
	if n.cw == nil {
		return -1
	}
	top := walk.IntFrom96DPI(14, n.cw.DPI())
	h := n.itemHeightPx()
	if h <= 0 || y < top {
		return -1
	}
	idx := (y - top) / h
	if idx < 0 || idx >= len(n.items) {
		return -1
	}
	return idx
}

func (n *uiNav) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || n.cw == nil || !n.cw.Enabled() {
		return
	}
	idx := n.indexAt(x, y)
	if idx < 0 {
		return
	}
	n.active = idx
	_ = n.cw.Invalidate()
	if n.onSelect != nil {
		n.onSelect(idx)
	}
}

func (n *uiNav) onMouseMove(x, y int, _ walk.MouseButton) {
	idx := n.indexAt(x, y)
	if idx == n.hover {
		return
	}
	n.hover = idx
	if n.cw != nil {
		_ = n.cw.Invalidate()
	}
}

func (n *uiNav) SetActive(idx int) {
	if idx < 0 || idx >= len(n.items) {
		return
	}
	n.active = idx
	if n.cw != nil {
		n.cw.Invalidate()
	}
}

func (n *uiNav) SetUnread(count int64) {}

func (n *uiNav) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if n.cw == nil {
		return nil
	}
	dpi := n.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := n.cw.ClientBoundsPixels()
	_ = uiFillRect(canvas, uiColBg, bounds)
	_ = uiDrawLine(canvas, uiColBorder, bounds.Width-px(1), 0, bounds.Width-px(1), bounds.Height)
	top := px(14)
	itemH := n.itemHeightPx()
	for i, label := range n.items {
		row := walk.Rectangle{X: px(8), Y: top + i*itemH + px(2), Width: bounds.Width - px(20), Height: itemH - px(4)}
		if i == n.active {
			_ = uiFillRoundRect(canvas, uiColSurface, row, px(8))
			_ = uiStrokeRoundRect(canvas, uiColBorder, row, px(8))
			_ = uiFillRoundRect(canvas, uiColAccent, walk.Rectangle{X: row.X + px(5), Y: row.Y + px(11), Width: px(2), Height: row.Height - px(22)}, px(1))
		} else if i == n.hover {
			_ = uiFillRoundRect(canvas, uiColHover, row, px(8))
		}
		color := uiColSecondary
		font := uiSmallTextFont
		if i == n.active {
			color, font = uiColText, uiBodyStrongFont
		}
		_ = canvas.DrawTextPixels(label, font, color,
			walk.Rectangle{X: row.X + px(18), Y: row.Y, Width: row.Width - px(26), Height: row.Height},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	}
	return nil
}

// uiSwitch 是设置页用的自绘开关，保持与 CheckBox 相同的 Checked/SetChecked 语义。
type uiSwitch struct {
	cw       *walk.CustomWidget
	checked  bool
	onToggle func(bool)
}

func newUISwitch(checked bool, onToggle func(bool)) *uiSwitch {
	return &uiSwitch{checked: checked, onToggle: onToggle}
}

func (s *uiSwitch) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &s.cw,
		MinSize:             declarative.Size{Width: 44, Height: 24},
		MaxSize:             declarative.Size{Width: 44, Height: 24},
		InvalidatesOnResize: true,
		PaintPixels:         s.paintPixels,
		OnMouseDown:         s.onMouseDown,
	}
}

func (s *uiSwitch) Checked() bool { return s.checked }

func (s *uiSwitch) SetChecked(checked bool) {
	if s.checked == checked {
		return
	}
	s.checked = checked
	s.invalidate()
}

func (s *uiSwitch) SetEnabled(on bool) {
	if s.cw != nil {
		s.cw.SetEnabled(on)
		s.invalidate()
	}
}

func (s *uiSwitch) invalidate() {
	if s.cw != nil {
		_ = s.cw.Invalidate()
	}
}

func (s *uiSwitch) onMouseDown(_, _ int, button walk.MouseButton) {
	if button != walk.LeftButton || s.cw == nil || !s.cw.Enabled() {
		return
	}
	_ = s.cw.SetFocus()
	s.checked = !s.checked
	s.invalidate()
	if s.onToggle != nil {
		s.onToggle(s.checked)
	}
}

func (s *uiSwitch) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if s.cw == nil {
		return nil
	}
	dpi := s.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := s.cw.ClientBoundsPixels()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	trackH := px(20)
	if trackH > bounds.Height {
		trackH = bounds.Height
	}
	trackY := (bounds.Height - trackH) / 2
	track := walk.Rectangle{X: 2, Y: trackY, Width: bounds.Width - 4, Height: trackH}
	trackColor := uiColBorderStrong
	if s.checked {
		trackColor = uiColAccent
	}
	if !s.cw.Enabled() {
		trackColor = uiColBorder
	}
	_ = uiFillRoundRect(canvas, trackColor, track, trackH/2)
	knob := trackH - px(4)
	knobX := track.X + px(2)
	if s.checked {
		knobX = track.X + track.Width - knob - px(2)
	}
	knobColor := uiColSurface
	if !s.cw.Enabled() {
		knobColor = uiColSurface2
	}
	_ = uiFillRoundRect(canvas, knobColor, walk.Rectangle{X: knobX, Y: trackY + px(2), Width: knob, Height: knob}, knob/2)
	return nil
}

// uiSegmented 是自绘的分段选择器，用来替代设置页里样式普通的下拉框。
type uiSegmented struct {
	cw       *walk.CustomWidget
	items    []string
	active   int
	hover    int
	onSelect func(int)
	hits     []walk.Rectangle
}

func newUISegmented(items []string, active int, onSelect func(int)) *uiSegmented {
	return &uiSegmented{items: append([]string(nil), items...), active: active, hover: -1, onSelect: onSelect}
}

func (g *uiSegmented) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &g.cw,
		MinSize:             declarative.Size{Width: 216, Height: 32},
		MaxSize:             declarative.Size{Width: 216, Height: 32},
		InvalidatesOnResize: true,
		PaintPixels:         g.paintPixels,
		OnMouseDown:         g.onMouseDown,
		OnMouseMove:         g.onMouseMove,
	}
}

func (g *uiSegmented) CurrentIndex() int { return g.active }

func (g *uiSegmented) SetCurrentIndex(index int) {
	if index < 0 || index >= len(g.items) || g.active == index {
		return
	}
	g.active = index
	g.invalidate()
}

func (g *uiSegmented) SetEnabled(on bool) {
	if g.cw != nil {
		g.cw.SetEnabled(on)
		g.invalidate()
	}
}

func (g *uiSegmented) invalidate() {
	if g.cw != nil {
		_ = g.cw.Invalidate()
	}
}

func (g *uiSegmented) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || g.cw == nil || !g.cw.Enabled() {
		return
	}
	for i, r := range g.hits {
		if uiPointInRect(x, y, r) {
			if i == g.active {
				return
			}
			g.active = i
			g.invalidate()
			if g.onSelect != nil {
				g.onSelect(i)
			}
			return
		}
	}
}

func (g *uiSegmented) onMouseMove(x, y int, _ walk.MouseButton) {
	if g.cw == nil || !g.cw.Enabled() {
		return
	}
	hover := -1
	for i, r := range g.hits {
		if uiPointInRect(x, y, r) {
			hover = i
			break
		}
	}
	if hover == g.hover {
		return
	}
	g.hover = hover
	g.invalidate()
}

func (g *uiSegmented) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if g.cw == nil || len(g.items) == 0 {
		return nil
	}
	dpi := g.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := g.cw.ClientBoundsPixels()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	_ = uiFillRoundRect(canvas, uiColSurface2, bounds, px(8))
	enabled := g.cw.Enabled()
	hits := make([]walk.Rectangle, len(g.items))
	segmentW := bounds.Width / len(g.items)
	for i, label := range g.items {
		r := walk.Rectangle{X: i * segmentW, Y: 0, Width: segmentW, Height: bounds.Height}
		if i == len(g.items)-1 {
			r.Width = bounds.Width - i*segmentW
		}
		hits[i] = r
		textColor := uiColSecondary
		font := uiBodyFont
		if i == g.active {
			pill := walk.Rectangle{X: r.X + px(2), Y: px(2), Width: r.Width - px(4), Height: r.Height - px(4)}
			_ = uiFillRoundRect(canvas, uiColSurface, pill, px(6))
			_ = uiStrokeRoundRect(canvas, uiColBorder, pill, px(6))
			textColor, font = uiColAccentText, uiBodyStrongFont
		} else if i == g.hover {
			textColor = uiColText
		}
		if !enabled && i != g.active {
			textColor = uiColMuted
		}
		_ = canvas.DrawTextPixels(label, font, textColor, r,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
	}
	g.hits = hits
	return nil
}

// uiFillSpacer 是设置页用的空白弹性填充：它在 VBox 里属于「可增长」控件，
// 用很大的 StretchFactor 把剩余高度全部吃掉，避免纵向布局把空隙平摊到每张卡片上。
type uiFillSpacer struct {
	cw    *walk.CustomWidget
	color walk.Color
}

func newUIFillSpacer(color walk.Color) *uiFillSpacer {
	return &uiFillSpacer{color: color}
}

func (s *uiFillSpacer) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:      &s.cw,
		StretchFactor: 1000,
		MinSize:       declarative.Size{Height: 1},
		PaintPixels: func(canvas *walk.Canvas, bounds walk.Rectangle) error {
			return uiFillRect(canvas, s.color, bounds)
		},
	}
}

func mustUIBrush(color walk.Color) walk.Brush {
	b, _ := walk.NewSolidColorBrush(color)
	return b
}

func uiPointInRect(x, y int, r walk.Rectangle) bool {
	return x >= r.X && y >= r.Y && x < r.X+r.Width && y < r.Y+r.Height
}

func uiRelativeShortTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	local := t.Local()
	now := time.Now()
	y1, m1, d1 := local.Date()
	y2, m2, d2 := now.Date()
	yesterday := now.AddDate(0, 0, -1)
	y3, m3, d3 := yesterday.Date()
	switch {
	case y1 == y2 && m1 == m2 && d1 == d2:
		return "今天 " + local.Format("15:04")
	case y1 == y3 && m1 == m3 && d1 == d3:
		return "昨天 " + local.Format("15:04")
	case y1 == y2:
		return local.Format("01-02 15:04")
	default:
		return local.Format("2006-01-02")
	}
}

// uiTabs 是编辑式下划线标签（与主站 UIkit tab 的视觉一致），用于详情区按需切换任务面板。
type uiTabs struct {
	cw       *walk.CustomWidget
	items    []string
	active   int
	hover    int
	onSelect func(int)
	hits     []walk.Rectangle
}

func newUITabs(items []string, active int, onSelect func(int)) *uiTabs {
	return &uiTabs{items: append([]string(nil), items...), active: active, hover: -1, onSelect: onSelect}
}

func (t *uiTabs) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &t.cw,
		MinSize:             declarative.Size{Width: 220, Height: 38},
		MaxSize:             declarative.Size{Height: 38},
		InvalidatesOnResize: true,
		PaintPixels:         t.paintPixels,
		OnMouseDown:         t.onMouseDown,
		OnMouseMove:         t.onMouseMove,
	}
}

func (t *uiTabs) SetItems(items []string) {
	t.items = append([]string(nil), items...)
	if t.active >= len(t.items) {
		t.active = 0
	}
	t.hits = nil
	t.invalidate()
}

func (t *uiTabs) SetActive(index int) {
	if index < 0 || index >= len(t.items) {
		return
	}
	t.active = index
	t.invalidate()
}

func (t *uiTabs) invalidate() {
	if t.cw != nil {
		_ = t.cw.Invalidate()
	}
}

func (t *uiTabs) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || t.cw == nil || !t.cw.Enabled() {
		return
	}
	for i, r := range t.hits {
		if uiPointInRect(x, y, r) {
			if i != t.active {
				t.active = i
				t.invalidate()
				if t.onSelect != nil {
					t.onSelect(i)
				}
			}
			return
		}
	}
}

func (t *uiTabs) onMouseMove(x, y int, _ walk.MouseButton) {
	hover := -1
	for i, r := range t.hits {
		if uiPointInRect(x, y, r) {
			hover = i
			break
		}
	}
	if hover == t.hover {
		return
	}
	t.hover = hover
	t.invalidate()
}

func (t *uiTabs) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if t.cw == nil {
		return nil
	}
	dpi := t.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := t.cw.ClientBoundsPixels()
	w, h := bounds.Width, bounds.Height
	if w <= 0 || h <= 0 {
		return nil
	}
	_ = uiFillRect(canvas, uiColSurface, bounds)
	_ = uiDrawLine(canvas, uiColBorder, 0, h-px(1), w, h-px(1))
	hits := make([]walk.Rectangle, len(t.items))
	x := 0
	for i, label := range t.items {
		font := uiBodyFont
		color := uiColSecondary
		if i == t.active {
			font, color = uiBodyStrongFont, uiColText
		} else if i == t.hover {
			color = uiColAccentText
		}
		tw := uiTextWidth(canvas, label, font) + px(4)
		rect := walk.Rectangle{X: x, Y: 0, Width: tw + px(20), Height: h}
		hits[i] = rect
		_ = canvas.DrawTextPixels(label, font, color,
			walk.Rectangle{X: x + px(2), Y: 0, Width: tw + px(2), Height: h - px(2)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		if i == t.active {
			_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: x + px(2), Y: h - px(3), Width: tw, Height: px(2)})
		}
		x += tw + px(24)
		if x > w {
			break
		}
	}
	t.hits = hits
	return nil
}

// ---- 登录页品牌栏 ----

// uiIntroPanel 复刻主站认证页的编辑式左栏：大标题、短蓝线、编号说明。
type uiIntroPanel struct {
	cw *walk.CustomWidget
}

func newUIIntroPanel() *uiIntroPanel { return &uiIntroPanel{} }

func (p *uiIntroPanel) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &p.cw,
		StretchFactor:       1,
		MinSize:             declarative.Size{Width: 372, Height: 480},
		MaxSize:             declarative.Size{Width: 372},
		InvalidatesOnResize: true,
		PaintPixels:         p.paintPixels,
	}
}

func (p *uiIntroPanel) paintPixels(canvas *walk.Canvas, _ walk.Rectangle) error {
	initUIThemeFonts()
	if p.cw == nil {
		return nil
	}
	dpi := p.cw.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bounds := p.cw.ClientBoundsPixels()
	w, h := bounds.Width, bounds.Height
	if w <= 0 || h <= 0 {
		return nil
	}
	_ = uiFillRect(canvas, uiColBg, bounds)

	left := px(46)
	_ = canvas.DrawTextPixels("TAMABOX  /  DESKTOP", uiMicroBoldFont, uiColAccent,
		walk.Rectangle{X: left, Y: px(44), Width: w - px(80), Height: px(18)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	_ = canvas.DrawTextPixels("把提问，", uiHeroFont, uiColText,
		walk.Rectangle{X: left - px(2), Y: px(88), Width: w - px(80), Height: px(54)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	line2 := "装进桌面。"
	l2w := uiTextWidth(canvas, line2, uiHeroFont)
	_ = uiFillRect(canvas, uiColAccentMark, walk.Rectangle{X: left - px(2), Y: px(158), Width: l2w + px(2), Height: px(18)})
	_ = canvas.DrawTextPixels(line2, uiHeroFont, uiColText,
		walk.Rectangle{X: left - px(2), Y: px(144), Width: w - px(80), Height: px(54)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)

	lede := []string{"狼的提问箱 Windows 客户端。", "常驻托盘，新提问即时提醒，", "回复不必离开桌面。"}
	for i, line := range lede {
		_ = canvas.DrawTextPixels(line, uiBodyFont, uiColSecondary,
			walk.Rectangle{X: left, Y: px(230 + i*28), Width: w - px(80), Height: px(24)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	}
	_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: left, Y: px(340), Width: px(44), Height: px(3)})

	points := []struct {
		num  string
		line string
	}{
		{"01", "设备密钥登录，一年免密"},
		{"02", "新提问、新私信即时提醒"},
		{"03", "不依赖 WebView2，原生轻量"},
	}
	top := px(372)
	for i, pt := range points {
		y := top + i*px(50)
		_ = uiDrawLine(canvas, uiColBorder, left, y, w-px(44), y)
		_ = canvas.DrawTextPixels(pt.num, uiIndexFont, uiColAccent,
			walk.Rectangle{X: left, Y: y + px(14), Width: px(30), Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		_ = canvas.DrawTextPixels(pt.line, uiSmallTextFont, uiColSecondary,
			walk.Rectangle{X: left + px(42), Y: y + px(14), Width: w - left - px(82), Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	}
	_ = uiDrawLine(canvas, uiColBorder, left, top+px(150), w-px(44), top+px(150))

	if h > px(610) {
		_ = canvas.DrawTextPixels("TAMABOX  ·  WINDOWS", uiMicroFont, uiColMuted,
			walk.Rectangle{X: left, Y: h - px(48), Width: w - px(80), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	}
	return nil
}
