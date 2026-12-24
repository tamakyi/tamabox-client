//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// insightsPage 是箱主私有的「数据洞察」页。它只读展示服务端 /insights
// 已聚合好的数据；所有指标/趋势计算都在服务端，客户端只负责排版。
type insightsPage struct {
	app  *mainApp
	root *walk.Composite
	view *uiInsightsView

	data    *clientInsights
	loading bool
	loaded  bool
	seq     int
	cancel  context.CancelFunc
}

func (p *insightsPage) page() declarative.Composite {
	if p.view == nil {
		p.view = &uiInsightsView{page: p}
	}
	return declarative.Composite{
		AssignTo:   &p.root,
		Visible:    false,
		Background: uiThemeBgBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 24, Top: 8, Right: 24, Bottom: 14},
			Spacing:   8,
		},
		Children: []declarative.Widget{p.view.widget()},
	}
}

func (p *insightsPage) bind() {
	p.view.bindWheel()
}

func (p *insightsPage) ensureLoaded() {
	if !p.loaded && !p.loading {
		p.load()
	}
}

func (p *insightsPage) load() {
	if p.app == nil || p.app.closed.Load() {
		return
	}
	if p.cancel != nil {
		p.cancel()
	}
	p.seq++
	seq := p.seq
	p.loading = true
	if p.view != nil {
		p.view.errorText = ""
		if p.view.cw != nil {
			_ = p.view.cw.Invalidate()
		}
	}
	p.app.setStatus("正在加载数据洞察…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	p.cancel = cancel
	go func() {
		defer cancel()
		data, err := p.app.api.Insights(ctx)
		p.app.runOnUI(func() {
			if p.app.closed.Load() || seq != p.seq {
				return
			}
			p.loading = false
			p.cancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					p.app.handleKeyInvalid()
					return
				}
				p.view.errorText = "加载数据洞察失败：" + err.Error()
				if p.view.cw != nil {
					_ = p.view.cw.Invalidate()
				}
				p.app.setStatus("加载数据洞察失败：" + err.Error())
				return
			}
			firstLoad := p.data == nil
			p.data = data
			p.loaded = true
			p.view.errorText = ""
			if firstLoad {
				p.view.scroll = 0
			}
			if p.view.cw != nil {
				_ = p.view.cw.Invalidate()
			}
			p.app.setStatus(fmt.Sprintf("数据洞察已加载：累计浏览 %d 次", data.All.PV))
		})
	}()
}

type uiInsightsView struct {
	cw         *walk.CustomWidget
	page       *insightsPage
	scroll     int
	maxScroll  int
	contentH   int
	errorText  string
	wheelBound bool
	// 当前重绘期间的绘图区宽度；用于在 Canvas 不可见时避免除零。
	drawing bool
}

func (v *uiInsightsView) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &v.cw,
		MinSize:             declarative.Size{Height: 280},
		StretchFactor:       1,
		InvalidatesOnResize: true,
		PaintPixels:         v.paintPixels,
	}
}

func (v *uiInsightsView) bindWheel() {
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
		step := walk.IntFrom96DPI(58, v.cw.DPI())
		v.scroll -= delta * step / 120
		v.clampScroll()
		_ = v.cw.Invalidate()
	})
}

func (v *uiInsightsView) clampScroll() {
	if v.scroll < 0 {
		v.scroll = 0
	}
	if v.maxScroll < 0 {
		v.maxScroll = 0
	}
	if v.scroll > v.maxScroll {
		v.scroll = v.maxScroll
	}
}

func (v *uiInsightsView) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	_ = uiFillRect(canvas, uiColSurface, bounds)
	if v.cw == nil || v.page == nil {
		return nil
	}
	dpi := canvas.DPI()
	px := func(n int) int { return walk.IntFrom96DPI(n, dpi) }
	if v.errorText != "" {
		_ = canvas.DrawTextPixels(v.errorText, uiBodyFont, uiColDanger, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
		return nil
	}
	if v.page.data == nil {
		msg := "正在加载数据洞察…"
		if !v.page.loading && v.page.loaded {
			msg = "暂无数据，点击右上角刷新重试。"
		}
		_ = canvas.DrawTextPixels(msg, uiBodyFont, uiColMuted, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		return nil
	}
	v.contentH = v.paintContent(canvas, bounds, px)
	v.maxScroll = v.contentH - bounds.Height
	if v.maxScroll < 0 {
		v.maxScroll = 0
	}
	if v.scroll > v.maxScroll {
		v.scroll = v.maxScroll
	}
	if v.maxScroll > 0 {
		trackX := bounds.X + bounds.Width - px(7)
		trackY := bounds.Y + px(2)
		trackH := bounds.Height - px(4)
		if trackH >= px(8) {
			_ = uiFillRoundRect(canvas, uiColSurface2, walk.Rectangle{X: trackX, Y: trackY, Width: px(4), Height: trackH}, px(2))
			thumbH := trackH * bounds.Height / (v.contentH + px(1))
			if thumbH < px(24) {
				thumbH = px(24)
			}
			if thumbH > trackH {
				thumbH = trackH
			}
			denom := v.contentH - bounds.Height
			thumbY := trackY
			if denom > 0 {
				thumbY += (trackH - thumbH) * v.scroll / denom
			}
			_ = uiFillRoundRect(canvas, uiColBorderStrong, walk.Rectangle{X: trackX, Y: thumbY, Width: px(4), Height: thumbH}, px(2))
		}
	}
	return nil
}

func (v *uiInsightsView) sectionHeader(canvas *walk.Canvas, title, caption string, left, right, y int, px func(int) int) int {
	rect := walk.Rectangle{X: left, Y: y - v.scroll, Width: right - left, Height: px(26)}
	_ = canvas.DrawTextPixels(title, uiHeadingFont, uiColText, rect,
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	if caption != "" {
		titleW := uiTextWidth(canvas, title, uiHeadingFont)
		maxCaption := right - left - titleW - px(18)
		if maxCaption > 0 {
			cw := uiTextWidth(canvas, caption, uiSmallTextFont)
			if cw > maxCaption {
				cw = maxCaption
			}
			_ = canvas.DrawTextPixels(caption, uiSmallTextFont, uiColMuted,
				walk.Rectangle{X: right - cw, Y: y - v.scroll, Width: cw + px(2), Height: px(26)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		}
	}
	return y + px(31)
}

func insightNumber(n int64) string {
	s := fmt.Sprintf("%d", n)
	if n < 1000 {
		return s
	}
	// 千分位：数据变大后 123456 这类数字直接读错位，表格型 UI 里不值得省这两个逗号。
	var b strings.Builder
	for i, r := range []rune(s) {
		if i > 0 && (len([]rune(s))-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func insightPercent(v float64) string {
	if v == 0 {
		return "0%"
	}
	if v == float64(int64(v)) {
		return fmt.Sprintf("%.0f%%", v)
	}
	return fmt.Sprintf("%.1f%%", v)
}

func (v *uiInsightsView) paintContent(canvas *walk.Canvas, bounds walk.Rectangle, px func(int) int) int {
	d := v.page.data
	left := px(18)
	right := bounds.Width - px(22)
	y := px(10)
	since := ""
	if !d.Since.IsZero() {
		since = "自 " + d.Since.Local().Format("2006-01-02") + " 起"
	}
	y = v.sectionHeader(canvas, "概览", since, left, right, y, px)
	if !d.HasViews {
		_ = canvas.DrawTextPixels("还没有访问记录；有人打开你的提问页后，这里就会开始累计数据。", uiSmallTextFont, uiColWarn,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: right - left, Height: px(24)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		y += px(27)
	}
	y = v.drawWindowCards(canvas, left, y, right-left, px)
	y += px(8)
	y = v.drawMetricCards(canvas, d, left, y, right-left, px)
	y += px(10)
	y = v.drawTrend(canvas, d, left, y, right-left, px)
	y += px(10)
	y = v.drawHours(canvas, d, left, y, right-left, px)
	y += px(10)
	y = v.drawFunnel(canvas, d, left, y, right-left, px)
	if len(d.Conclusions) > 0 {
		y += px(8)
		y = v.sectionHeader(canvas, "洞察", "", left, right, y, px)
		for _, c := range d.Conclusions {
			lines := chatWrapText(canvas, c, uiBodyFont, right-left-px(16))
			_ = canvas.DrawTextPixels("·", uiBodyStrongFont, uiColAccent,
				walk.Rectangle{X: left, Y: y - v.scroll, Width: px(12), Height: px(22)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
			for _, line := range lines {
				_ = canvas.DrawTextPixels(line, uiBodyFont, uiColSecondary,
					walk.Rectangle{X: left + px(16), Y: y - v.scroll, Width: right - left - px(18), Height: px(22)},
					walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
				y += px(22)
			}
			y += px(3)
		}
	}
	return y + px(10)
}

func (v *uiInsightsView) drawWindowCards(canvas *walk.Canvas, left, y, width int, px func(int) int) int {
	d := v.page.data
	cards := []struct {
		title string
		w     clientInsightWindow
	}{
		{"今天", d.Today}, {"近 7 天", d.Week}, {"近 30 天", d.Month}, {"全部", d.All},
	}
	cols := 4
	if width < px(760) {
		cols = 2
	}
	if width < px(420) {
		cols = 1
	}
	gap := px(12)
	cardH := px(92)
	cardW := (width - gap*(cols-1)) / cols
	if cardW < px(160) {
		cardW = px(160)
	}
	for i, c := range cards {
		row, col := i/cols, i%cols
		r := walk.Rectangle{X: left + col*(cardW+gap), Y: y + row*(cardH+gap), Width: cardW, Height: cardH}
		draw := r
		draw.Y -= v.scroll
		_ = uiFillRoundRect(canvas, uiColSurface2, draw, px(10))
		_ = uiStrokeRoundRect(canvas, uiColBorder, walk.Rectangle{X: draw.X, Y: draw.Y, Width: draw.Width - 1, Height: draw.Height - 1}, px(10))
		_ = canvas.DrawTextPixels(c.title, uiSmallTextFont, uiColMuted,
			walk.Rectangle{X: draw.X + px(14), Y: draw.Y + px(8), Width: draw.Width - px(28), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		if c.w.HasDelta {
			delta := fmt.Sprintf("%+.0f%%", c.w.Delta)
			dc := uiColSuccess
			if c.w.Delta < 0 {
				dc = uiColDanger
			}
			dw := uiTextWidth(canvas, delta, uiMicroBoldFont)
			_ = canvas.DrawTextPixels(delta, uiMicroBoldFont, dc,
				walk.Rectangle{X: draw.X + draw.Width - px(14) - dw, Y: draw.Y + px(8), Width: dw + px(2), Height: px(20)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		}
		pvText := insightNumber(c.w.PV)
		_ = canvas.DrawTextPixels(pvText, uiDialogTitleFont, uiColText,
			walk.Rectangle{X: draw.X + px(14), Y: draw.Y + px(28), Width: draw.Width - px(28), Height: px(34)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		pvW := uiTextWidth(canvas, pvText, uiDialogTitleFont)
		_ = canvas.DrawTextPixels("浏览", uiSmallTextFont, uiColMuted,
			walk.Rectangle{X: draw.X + px(14) + pvW + px(8), Y: draw.Y + px(38), Width: px(40), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		sub := fmt.Sprintf("访客 %s  ·  提问 %s  ·  回答 %s", insightNumber(c.w.UV), insightNumber(c.w.Questions), insightNumber(c.w.Answers))
		_ = canvas.DrawTextPixels(sub, uiSmallTextFont, uiColSecondary,
			walk.Rectangle{X: draw.X + px(14), Y: draw.Y + px(64), Width: draw.Width - px(28), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	}
	rows := (len(cards) + cols - 1) / cols
	return y + rows*(cardH+gap) - gap
}

func (v *uiInsightsView) drawMetricCards(canvas *walk.Canvas, d *clientInsights, left, y, width int, px func(int) int) int {
	cards := []struct {
		title, value, sub string
	}{
		{"回答率", insightPercent(d.AnswerRate), ""},
		{"24 小时内回复率", insightPercent(d.FastReply), ""},
		{"平均回复用时", func() string {
			if d.Funnel.AvgReplyHour > 0 {
				return fmt.Sprintf("%.1f 小时", d.Funnel.AvgReplyHour)
			}
			return "—"
		}(), ""},
		{"访问高峰时段", func() string {
			if d.PeakHourN <= 0 {
				return "—"
			}
			return fmt.Sprintf("%02d:00–%02d:00", d.PeakHour, (d.PeakHour+1)%24)
		}(), func() string {
			if d.PeakHourN > 0 {
				return fmt.Sprintf("近 30 天 %s 次浏览", insightNumber(d.PeakHourN))
			}
			return ""
		}()},
	}
	cols := 4
	if width < px(720) {
		cols = 2
	}
	if width < px(400) {
		cols = 1
	}
	gap := px(12)
	h := px(76)
	w := (width - gap*(cols-1)) / cols
	rows := (len(cards) + cols - 1) / cols
	for i, c := range cards {
		row, col := i/cols, i%cols
		r := walk.Rectangle{X: left + col*(w+gap), Y: y + row*(h+gap), Width: w, Height: h}
		draw := r
		draw.Y -= v.scroll
		_ = uiFillRoundRect(canvas, uiColSurface, draw, px(10))
		_ = uiStrokeRoundRect(canvas, uiColBorder, walk.Rectangle{X: draw.X, Y: draw.Y, Width: draw.Width - 1, Height: draw.Height - 1}, px(10))
		_ = canvas.DrawTextPixels(c.title, uiSmallTextFont, uiColMuted,
			walk.Rectangle{X: draw.X + px(12), Y: draw.Y + px(7), Width: draw.Width - px(24), Height: px(18)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		// 回答率如果服务端给了 answer_rate_text（100% / 80%），直接使用；旁边的小字显示精确百分比。
		value := c.value
		_ = canvas.DrawTextPixels(value, uiHeadingFont, uiColText,
			walk.Rectangle{X: draw.X + px(12), Y: draw.Y + px(25), Width: draw.Width - px(24), Height: px(24)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		if c.sub != "" && c.title == "访问高峰时段" {
			_ = canvas.DrawTextPixels(c.sub, uiMicroFont, uiColMuted,
				walk.Rectangle{X: draw.X + px(12), Y: draw.Y + px(51), Width: draw.Width - px(24), Height: px(16)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		}
	}
	return y + rows*(h+gap) - gap
}

func valueOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func (v *uiInsightsView) drawTrend(canvas *walk.Canvas, d *clientInsights, left, y, width int, px func(int) int) int {
	right := left + width
	y = v.sectionHeader(canvas, "近 30 天趋势", "浏览 PV / 提问数", left, right, y, px)
	days := d.Days
	if len(days) == 0 {
		_ = canvas.DrawTextPixels("暂无趋势数据。", uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: width, Height: px(28)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		return y + px(34)
	}
	chartH := px(112)
	baseY := y + chartH
	_ = uiDrawLine(canvas, uiColBorder, left, baseY-v.scroll, right, baseY-v.scroll)

	if width > px(280) {
		lx := right - px(126)
		_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: lx, Y: y - v.scroll + px(9), Width: px(9), Height: px(9)})
		_ = canvas.DrawTextPixels("浏览", uiMicroFont, uiColMuted,
			walk.Rectangle{X: lx + px(13), Y: y - v.scroll + px(3), Width: px(36), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		qx := lx + px(54)
		_ = uiFillRect(canvas, uiColSuccess, walk.Rectangle{X: qx, Y: y - v.scroll + px(9), Width: px(9), Height: px(9)})
		_ = canvas.DrawTextPixels("提问", uiMicroFont, uiColMuted,
			walk.Rectangle{X: qx + px(13), Y: y - v.scroll + px(3), Width: px(36), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
	}

	n := len(days)
	gap := px(4)
	if n > 0 && width-gap*(n-1) < n*2 {
		gap = 0
	}
	barW := px(2)
	if n > 0 {
		barW = (width - gap*(n-1)) / n
		if barW < px(2) {
			barW = px(2)
		}
	}
	for i, day := range days {
		x := left + i*(barW+gap)
		pvH := int(float64(chartH-1) * day.PVHeight / 100)
		if day.PV > 0 && pvH < 1 {
			pvH = 1
		}
		qH := int(float64(chartH-1) * day.QHeight / 100)
		if day.Questions > 0 && qH < 1 {
			qH = 1
		}
		pvW := barW * 2 / 3
		if pvW < 1 {
			pvW = 1
		}
		qW := barW - pvW - px(2)
		if qW < 1 {
			qW = 1
		}
		if pvH > 0 {
			_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: x, Y: baseY - v.scroll - pvH, Width: pvW, Height: pvH})
		}
		if qH > 0 && pvW+px(2) < barW {
			_ = uiFillRect(canvas, uiColSuccess, walk.Rectangle{X: x + pvW + px(2), Y: baseY - v.scroll - qH, Width: qW, Height: qH})
		}
		if i%6 == 0 || i == n-1 {
			_ = canvas.DrawTextPixels(day.Label, uiMicroFont, uiColMuted,
				walk.Rectangle{X: x - px(5), Y: baseY - v.scroll + px(3), Width: barW + px(10), Height: px(18)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		}
	}
	return baseY + px(24) + px(8)
}

func (v *uiInsightsView) drawHours(canvas *walk.Canvas, d *clientInsights, left, y, width int, px func(int) int) int {
	right := left + width
	caption := "近 30 天浏览"
	if d.PeakHourN > 0 {
		caption += fmt.Sprintf(" · 高峰 %02d:00–%02d:00", d.PeakHour, (d.PeakHour+1)%24)
	}
	y = v.sectionHeader(canvas, "来访时段分布", caption, left, right, y, px)
	hours := d.Hours
	if len(hours) == 0 {
		_ = canvas.DrawTextPixels("暂无时段数据。", uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: width, Height: px(28)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		return y + px(34)
	}
	chartH := px(78)
	baseY := y + chartH
	_ = uiDrawLine(canvas, uiColBorder, left, baseY-v.scroll, right, baseY-v.scroll)
	n := len(hours)
	gap := px(3)
	if n > 0 && width-gap*(n-1) < n*2 {
		gap = 0
	}
	barW := (width - gap*(n-1)) / n
	if barW < px(2) {
		barW = px(2)
	}
	for i, h := range hours {
		x := left + i*(barW+gap)
		bh := int(float64(chartH-1) * h.Height / 100)
		if h.N > 0 && bh < 1 {
			bh = 1
		}
		if bh > 0 {
			_ = uiFillRect(canvas, uiColAccentMark, walk.Rectangle{X: x, Y: baseY - v.scroll - bh, Width: barW, Height: bh})
			if bh > px(3) {
				_ = uiFillRect(canvas, uiColAccent, walk.Rectangle{X: x, Y: baseY - v.scroll - bh, Width: barW, Height: px(2)})
			}
		}
		if i%3 == 0 || i == n-1 {
			_ = canvas.DrawTextPixels(fmt.Sprintf("%02d", h.Hour), uiMicroFont, uiColMuted,
				walk.Rectangle{X: x - px(5), Y: baseY - v.scroll + px(3), Width: barW + px(10), Height: px(18)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		}
	}
	return baseY + px(24) + px(8)
}

func (v *uiInsightsView) drawFunnel(canvas *walk.Canvas, d *clientInsights, left, y, width int, px func(int) int) int {
	right := left + width
	f := d.Funnel
	if f == nil {
		f = &clientInsightFunnel{}
	}
	y = v.sectionHeader(canvas, "提问处理漏斗", fmt.Sprintf("共 %s 个提问", insightNumber(f.Total)), left, right, y, px)
	if f.Total == 0 {
		_ = canvas.DrawTextPixels("还没有提问；等第一位访客来敲门吧。", uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: width, Height: px(28)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		return y + px(34)
	}
	rows := []struct {
		label string
		value int64
		color walk.Color
	}{
		{"全部提问", f.Total, uiColAccent},
		{"已回答", f.Answered, uiColSuccess},
		{"已读未答", f.ReadOnly, uiColWarn},
		{"未读未答", f.Unread, uiColDanger},
	}
	barX := left + px(92)
	valueW := px(64)
	barRight := right - valueW
	if barRight <= barX {
		barRight = barX + px(20)
	}
	trackW := barRight - barX
	for _, row := range rows {
		_ = canvas.DrawTextPixels(row.label, uiSmallTextFont, uiColSecondary,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: px(86), Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		track := walk.Rectangle{X: barX, Y: y - v.scroll + px(5), Width: trackW, Height: px(12)}
		_ = uiFillRoundRect(canvas, uiColSurface2, track, px(6))
		if f.Total > 0 && row.value > 0 {
			w := int(float64(trackW) * float64(row.value) / float64(f.Total))
			if w < px(4) {
				w = px(4)
			}
			if w > trackW {
				w = trackW
			}
			_ = uiFillRoundRect(canvas, row.color, walk.Rectangle{X: barX, Y: y - v.scroll + px(5), Width: w, Height: px(12)}, px(6))
		}
		_ = canvas.DrawTextPixels(insightNumber(row.value), uiSmallTextFont, uiColText,
			walk.Rectangle{X: right - valueW, Y: y - v.scroll, Width: valueW, Height: px(22)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
		y += px(28)
	}
	y += px(4)
	extra := fmt.Sprintf("私密 %s  ·  匿名 %s  ·  置顶 %s  ·  24 小时内回复 %s",
		insightNumber(f.Private), insightNumber(f.Anonymous), insightNumber(f.Pinned), insightNumber(f.RepliedIn24h))
	_ = canvas.DrawTextPixels(extra, uiSmallTextFont, uiColMuted,
		walk.Rectangle{X: left, Y: y - v.scroll, Width: width, Height: px(22)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	return y + px(28)
}
