//go:build windows

package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

type exploreHitKind uint8

const (
	exploreHitUser exploreHitKind = iota
	exploreHitTag
	exploreHitVote
)

type exploreHit struct {
	Rect walk.Rectangle
	Kind exploreHitKind
	Tag  string
	User clientExploreUser
	Vote clientExploreVote
}

// explorePage 是原生「探索」页，数据来自公开 JSON API /api/v1/explore。
// 页面本身不需要客户端密钥权限，但沿用 clientAPI 的服务器地址、超时和错误文案处理。
type explorePage struct {
	app  *mainApp
	root *walk.Composite

	tabs          *uiTabs
	filterRow     *walk.Composite
	votesToolbar  *walk.Composite
	searchEdit    *walk.LineEdit
	sortCombo     *walk.ComboBox
	searchBtn     *walk.PushButton
	resetBtn      *walk.PushButton
	shuffleBtn    *walk.PushButton
	randomVoteBtn *walk.PushButton
	pageLabel     *walk.Label
	prevBtn       *walk.PushButton
	nextBtn       *walk.PushButton
	pager         *walk.Composite
	view          *uiExploreView

	tab         int
	currentPage int
	loaded      bool
	loading     bool
	data        *clientExploreData
	loadSeq     int
	loadCancel  context.CancelFunc
	loadKey     clientExploreFilter
	suppress    bool
}

func (p *explorePage) page() declarative.Composite {
	if p.tabs == nil {
		p.tabs = newUITabs([]string{"发现箱主", "公开投票"}, 0, func(i int) { p.setTab(i) })
	}
	if p.view == nil {
		p.view = &uiExploreView{page: p}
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
		Children: []declarative.Widget{
			p.tabs.widget(),
			declarative.Composite{
				AssignTo: &p.filterRow,
				MaxSize:  declarative.Size{Height: 34},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.LineEdit{AssignTo: &p.searchEdit, CueBanner: "搜索箱主名字或标签，按回车搜索…", StretchFactor: 1, MinSize: declarative.Size{Height: 32}},
					declarative.ComboBox{AssignTo: &p.sortCombo, Model: []string{"最新在前", "最早在前"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 118, Height: 30}},
					declarative.PushButton{AssignTo: &p.searchBtn, Text: "搜索", MinSize: declarative.Size{Width: 76, Height: 32}},
					declarative.PushButton{AssignTo: &p.resetBtn, Text: "重置", MinSize: declarative.Size{Width: 64, Height: 32}},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &p.shuffleBtn, Text: "换一批推荐", MinSize: declarative.Size{Width: 100, Height: 32}},
				},
			},
			declarative.Composite{
				AssignTo: &p.votesToolbar,
				Visible:  false,
				MaxSize:  declarative.Size{Height: 34},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "公开投票 · 点击条目打开投票页", Font: uiSmallFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &p.randomVoteBtn, Text: "随机打开一票", MinSize: declarative.Size{Width: 108, Height: 32}},
				},
			},
			p.view.widget(),
			declarative.Composite{
				AssignTo: &p.pager,
				Visible:  false,
				MaxSize:  declarative.Size{Height: 32},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{AssignTo: &p.pageLabel, Text: "", Font: uiSmallFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &p.prevBtn, Text: "上一页", MinSize: declarative.Size{Width: 72, Height: 30}},
					declarative.PushButton{AssignTo: &p.nextBtn, Text: "下一页", MinSize: declarative.Size{Width: 72, Height: 30}},
				},
			},
		},
	}
}

func (p *explorePage) bind() {
	p.view.bindWheel()
	p.searchBtn.Clicked().Attach(p.loadFirstPage)
	p.searchEdit.EditingFinished().Attach(p.loadFirstPage)
	p.sortCombo.CurrentIndexChanged().Attach(func() {
		if !p.suppress {
			p.loadFirstPage()
		}
	})
	p.resetBtn.Clicked().Attach(p.resetFilters)
	p.shuffleBtn.Clicked().Attach(p.shuffle)
	p.randomVoteBtn.Clicked().Attach(p.openRandomVote)
	p.prevBtn.Clicked().Attach(func() {
		if p.currentPage > 1 {
			p.loadPage(p.currentPage - 1)
		}
	})
	p.nextBtn.Clicked().Attach(func() {
		if p.data != nil && p.data.HasNext {
			p.loadPage(p.currentPage + 1)
		}
	})
	p.searchBtn.SetEnabled(true)
	p.shuffleBtn.SetEnabled(false)
	p.prevBtn.SetEnabled(false)
	p.nextBtn.SetEnabled(false)
	uiStyleButton(p.searchBtn, uiButtonOutline)
	uiStyleButton(p.resetBtn, uiButtonGhost)
	uiStyleButton(p.shuffleBtn, uiButtonOutline)
	uiStyleButton(p.randomVoteBtn, uiButtonOutline)
	uiStyleButton(p.prevBtn, uiButtonOutline)
	uiStyleButton(p.nextBtn, uiButtonOutline)
	uiColorLabel(p.pageLabel, uiColMuted)
	p.setTab(0)
}

func (p *explorePage) ensureLoaded() {
	if !p.loaded && !p.loading {
		p.loadFirstPage()
	}
}

func (p *explorePage) currentFilter() clientExploreFilter {
	sort := "latest"
	if p.sortCombo != nil && p.sortCombo.CurrentIndex() == 1 {
		sort = "oldest"
	}
	query := ""
	if p.searchEdit != nil {
		query = p.searchEdit.Text()
	}
	return clientExploreFilter{Query: query, Sort: sort, Page: p.currentPage}
}

func (p *explorePage) loadFirstPage() {
	p.loadPage(1)
}

func (p *explorePage) loadPage(page int) {
	if p.app == nil || p.app.closed.Load() {
		return
	}
	if page < 1 {
		page = 1
	}
	filter := p.currentFilter()
	filter.Page = page
	if p.loading && p.loadKey == filter {
		return
	}
	if p.loadCancel != nil {
		p.loadCancel()
	}
	p.loadSeq++
	seq := p.loadSeq
	p.currentPage = page
	p.loading = true
	p.loadKey = filter
	if p.searchBtn != nil {
		p.searchBtn.SetEnabled(false)
	}
	if p.view != nil {
		p.view.errorText = ""
		if p.view.cw != nil {
			_ = p.view.cw.Invalidate()
		}
	}
	p.app.setStatus("正在加载探索内容…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	p.loadCancel = cancel
	go func() {
		defer cancel()
		data, err := p.app.api.Explore(ctx, filter)
		p.app.runOnUI(func() {
			if p.app.closed.Load() || seq != p.loadSeq {
				return
			}
			p.loading = false
			p.loadCancel = nil
			p.searchBtn.SetEnabled(true)
			if err != nil {
				p.view.errorText = "加载探索内容失败：" + err.Error()
				p.pageLabel.SetText("加载失败")
				p.prevBtn.SetEnabled(false)
				p.nextBtn.SetEnabled(false)
				if p.pager != nil && p.tab == 0 {
					p.pager.SetVisible(true)
				}
				_ = p.view.cw.Invalidate()
				p.app.setStatus("加载探索内容失败：" + err.Error())
				return
			}
			p.applyData(data)
		})
	}()
}

func (p *explorePage) applyData(data *clientExploreData) {
	if data == nil {
		return
	}
	firstLoad := p.data == nil
	p.data = data
	p.loaded = true
	p.currentPage = data.Page
	if p.shuffleBtn != nil {
		p.shuffleBtn.SetEnabled(true)
	}
	if p.view != nil {
		p.view.errorText = ""
		if firstLoad {
			p.view.scroll = 0
		}
		_ = p.view.cw.Invalidate()
	}
	p.updatePager()
	p.app.setStatus(fmt.Sprintf("探索已加载：%d 位箱主、%d 个公开投票", data.Total, len(data.AllVotes)))
}

func (p *explorePage) updatePager() {
	if p.pager == nil {
		return
	}
	p.pager.SetVisible(p.tab == 0 && p.data != nil)
	if p.data == nil {
		return
	}
	d := p.data
	if d.TotalPages <= 1 {
		_ = p.pageLabel.SetText(fmt.Sprintf("共 %d 位箱主", d.Total))
	} else {
		_ = p.pageLabel.SetText(fmt.Sprintf("第 %d / %d 页 · 共 %d 位箱主", d.Page, d.TotalPages, d.Total))
	}
	p.prevBtn.SetEnabled(d.HasPrev)
	p.nextBtn.SetEnabled(d.HasNext)
}

func (p *explorePage) setTab(tab int) {
	if tab < 0 || tab > 1 {
		return
	}
	p.tab = tab
	if p.tabs != nil {
		p.tabs.SetActive(tab)
	}
	win := p.app.win
	if win != nil {
		win.SetSuspended(true)
	}
	if p.filterRow != nil {
		p.filterRow.SetVisible(tab == 0)
	}
	if p.votesToolbar != nil {
		p.votesToolbar.SetVisible(tab == 1)
	}
	if p.pager != nil {
		p.pager.SetVisible(tab == 0 && p.data != nil)
	}
	p.updatePager()
	if win != nil {
		win.SetSuspended(false)
	}
	if p.view != nil {
		p.view.scroll = 0
		if p.view.cw != nil {
			_ = p.view.cw.Invalidate()
		}
	}
}

func (p *explorePage) resetFilters() {
	p.suppress = true
	if p.searchEdit != nil {
		_ = p.searchEdit.SetText("")
	}
	if p.sortCombo != nil && p.sortCombo.CurrentIndex() != 0 {
		p.sortCombo.SetCurrentIndex(0)
	}
	p.suppress = false
	p.loadFirstPage()
}

func (p *explorePage) applyTagFilter(tag string) {
	if p.searchEdit != nil {
		_ = p.searchEdit.SetText(tag)
	}
	if p.sortCombo != nil && p.sortCombo.CurrentIndex() != 0 {
		p.suppress = true
		p.sortCombo.SetCurrentIndex(0)
		p.suppress = false
	}
	p.loadFirstPage()
}

func (p *explorePage) shuffle() {
	if p.app == nil || p.data == nil {
		return
	}
	data := p.data
	p.shuffleBtn.SetEnabled(false)
	p.app.setStatus("正在换一批推荐箱主…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		users, err := p.app.api.ExploreRandom(ctx)
		p.app.runOnUI(func() {
			if p.app.closed.Load() {
				return
			}
			if p.data != data {
				return
			}
			p.shuffleBtn.SetEnabled(true)
			if err != nil {
				p.app.setStatus("换一批失败：" + err.Error())
				return
			}
			data.RecommendUsers = users
			if p.view != nil {
				_ = p.view.cw.Invalidate()
			}
			p.app.setStatus("推荐箱主已更新")
		})
	}()
}

func (p *explorePage) openRandomVote() {
	if p.data == nil || len(p.data.AllVotes) == 0 {
		showMessageBox(appTitle, "当前没有公开投票。")
		return
	}
	idx := int(time.Now().UnixNano() % int64(len(p.data.AllVotes)))
	if idx < 0 || idx >= len(p.data.AllVotes) {
		idx = 0
	}
	p.openVote(p.data.AllVotes[idx])
}

func (p *explorePage) absoluteUrl(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if p.app == nil || p.app.api == nil {
		return ""
	}
	return strings.TrimRight(p.app.api.server, "/") + "/" + strings.TrimLeft(path, "/")
}

func (p *explorePage) openUser(u clientExploreUser) {
	domain := strings.TrimSpace(u.Domain)
	if domain == "" {
		return
	}
	target := p.absoluteUrl("/_/" + url.PathEscape(domain))
	if target != "" {
		openURLs([]string{target})
		p.app.setStatus("已在浏览器打开箱主：" + u.Name)
	}
}

func (p *explorePage) openVote(v clientExploreVote) {
	path := strings.TrimSpace(v.URL)
	if path == "" && v.LinkToken != "" {
		path = "/vote/" + v.LinkToken
	}
	target := p.absoluteUrl(path)
	if target != "" {
		openURLs([]string{target})
		p.app.setStatus("已在浏览器打开投票：" + v.Title)
	}
}

func (p *explorePage) handleHit(h exploreHit) {
	switch h.Kind {
	case exploreHitUser:
		p.openUser(h.User)
	case exploreHitTag:
		p.applyTagFilter(h.Tag)
	case exploreHitVote:
		p.openVote(h.Vote)
	}
}

// ---- 探索内容自绘控件 ----

type uiExploreView struct {
	cw         *walk.CustomWidget
	page       *explorePage
	scroll     int
	maxScroll  int
	hits       []exploreHit
	errorText  string
	wheelBound bool
	contentH   int
}

func (v *uiExploreView) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &v.cw,
		MinSize:             declarative.Size{Height: 280},
		StretchFactor:       1,
		InvalidatesOnResize: true,
		PaintPixels:         v.paintPixels,
		OnMouseDown:         v.onMouseDown,
	}
}

func (v *uiExploreView) bindWheel() {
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

func (v *uiExploreView) clampScroll() {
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

func (v *uiExploreView) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || v.cw == nil || v.page == nil {
		return
	}
	_ = v.cw.SetFocus()
	cy := y + v.scroll
	for _, h := range v.hits {
		if uiPointInRect(x, cy, h.Rect) {
			v.page.handleHit(h)
			return
		}
	}
}

func (v *uiExploreView) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	_ = uiFillRect(canvas, uiColSurface, bounds)
	if v.cw == nil || v.page == nil {
		return nil
	}
	dpi := canvas.DPI()
	px := func(n int) int { return walk.IntFrom96DPI(n, dpi) }
	v.hits = v.hits[:0]
	if v.errorText != "" {
		_ = canvas.DrawTextPixels(v.errorText, uiBodyFont, uiColDanger, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
		v.contentH = bounds.Height + px(1)
		v.maxScroll = px(1)
		return nil
	}
	if v.page.data == nil {
		msg := "正在加载探索内容…"
		if !v.page.loading && v.page.loaded {
			msg = "暂时没有内容，点击右上角刷新重试。"
		}
		_ = canvas.DrawTextPixels(msg, uiBodyFont, uiColMuted, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		v.contentH = bounds.Height + px(1)
		v.maxScroll = px(1)
		return nil
	}
	left := px(18)
	right := bounds.Width - px(22)
	if v.page.tab == 1 {
		v.contentH = v.paintVotes(canvas, bounds, left, right, px)
	} else {
		v.contentH = v.paintUsers(canvas, bounds, left, right, px)
	}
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

func (v *uiExploreView) sectionHeader(canvas *walk.Canvas, title, caption string, left, right, y int, px func(int) int) int {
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

func (v *uiExploreView) paintUsers(canvas *walk.Canvas, bounds walk.Rectangle, left, right int, px func(int) int) int {
	d := v.page.data
	y := px(10)
	contentW := right - left
	y = v.sectionHeader(canvas, "推荐箱主", "根据公开资料随机推荐", left, right, y, px)
	y = v.drawUserGrid(canvas, d.RecommendUsers, left, y, contentW, px, "暂时没有推荐箱主。", "这里会推荐一些公开的箱主。")
	y += px(10)

	if len(d.HotTags) > 0 {
		y = v.sectionHeader(canvas, "热门标签", "点击标签搜索同好", left, right, y, px)
		y = v.drawTagCloud(canvas, d.HotTags, left, y, contentW, px)
		y += px(10)
	}

	title := "发现箱主"
	caption := fmt.Sprintf("共 %d 位", d.Total)
	if strings.TrimSpace(d.Keyword) != "" {
		title = "搜索结果：" + strings.TrimSpace(d.Keyword)
	}
	if d.Sort == "oldest" {
		caption += " · 最早在前"
	} else if d.Sort == "latest" {
		caption += " · 最新在前"
	}
	y = v.sectionHeader(canvas, title, caption, left, right, y, px)
	if len(d.Users) == 0 {
		msg := "还没有公开展示的箱主。"
		if strings.TrimSpace(d.Keyword) != "" {
			msg = "没有找到匹配的箱主，换一个关键词试试。"
		}
		_ = canvas.DrawTextPixels(msg, uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: contentW, Height: px(32)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		y += px(36)
	} else {
		y = v.drawUserGrid(canvas, d.Users, left, y, contentW, px, "", "")
	}
	return y + px(12)
}

func exploreGridColumns(contentW int, px func(int) int) int {
	if contentW < px(430) {
		return 1
	}
	if contentW < px(720) {
		return 2
	}
	return 3
}

func (v *uiExploreView) drawUserGrid(canvas *walk.Canvas, users []clientExploreUser, left, y, contentW int, px func(int) int, empty, emptyHint string) int {
	if len(users) == 0 {
		_ = canvas.DrawTextPixels(empty, uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: contentW, Height: px(28)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		if emptyHint != "" {
			_ = canvas.DrawTextPixels(emptyHint, uiSmallTextFont, uiColMuted,
				walk.Rectangle{X: left, Y: y - v.scroll + px(27), Width: contentW, Height: px(23)},
				walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		}
		return y + px(54)
	}
	cols := exploreGridColumns(contentW, px)
	gap := px(12)
	cardW := (contentW - gap*(cols-1)) / cols
	cardH := px(86)
	rows := (len(users) + cols - 1) / cols
	for i, u := range users {
		row, col := i/cols, i%cols
		r := walk.Rectangle{X: left + col*(cardW+gap), Y: y + row*(cardH+gap), Width: cardW, Height: cardH}
		v.drawUserCard(canvas, u, r, px)
	}
	return y + rows*(cardH+gap) - gap
}

func (v *uiExploreView) drawUserCard(canvas *walk.Canvas, u clientExploreUser, r walk.Rectangle, px func(int) int) {
	draw := r
	draw.Y -= v.scroll
	if draw.Y+r.Height < 0 {
		v.hits = append(v.hits, exploreHit{Rect: r, Kind: exploreHitUser, User: u})
		return
	}
	_ = uiFillRoundRect(canvas, uiColSurface2, draw, px(10))
	_ = uiStrokeRoundRect(canvas, uiColBorder, walk.Rectangle{X: draw.X, Y: draw.Y, Width: draw.Width - 1, Height: draw.Height - 1}, px(10))

	av := px(42)
	avRect := walk.Rectangle{X: draw.X + px(13), Y: draw.Y + (draw.Height-av)/2, Width: av, Height: av}
	_ = canvas.FillEllipsePixels(mustUIBrush(uiColAccentSoft), avRect)
	initial := "?"
	if rs := []rune(strings.TrimSpace(u.Name)); len(rs) > 0 {
		initial = string(rs[0])
	}
	_ = canvas.DrawTextPixels(initial, uiHeadingFont, uiColAccentText, avRect,
		walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)

	textX := draw.X + px(66)
	textW := draw.Width - px(80)
	if textW < px(20) {
		textW = px(20)
	}
	_ = canvas.DrawTextPixels(u.Name, uiBodyStrongFont, uiColText,
		walk.Rectangle{X: textX, Y: draw.Y + px(8), Width: textW, Height: px(22)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	intro := strings.TrimSpace(u.Intro)
	introColor := uiColSecondary
	if intro == "" {
		intro = "这个箱主还没有写简介"
		introColor = uiColMuted
	}
	_ = canvas.DrawTextPixels(intro, uiSmallTextFont, introColor,
		walk.Rectangle{X: textX, Y: draw.Y + px(30), Width: textW, Height: px(20)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	tagText := ""
	for i, tag := range u.TagList {
		if i >= 3 {
			break
		}
		if tagText != "" {
			tagText += "  "
		}
		tagText += "#" + tag
	}
	tagColor := uiColAccentText
	if tagText == "" {
		tagText = "暂无标签"
		tagColor = uiColMuted
	}
	_ = canvas.DrawTextPixels(tagText, uiMicroFont, tagColor,
		walk.Rectangle{X: textX, Y: draw.Y + px(53), Width: textW, Height: px(20)},
		walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
	v.hits = append(v.hits, exploreHit{Rect: r, Kind: exploreHitUser, User: u})
}

func (v *uiExploreView) drawTagCloud(canvas *walk.Canvas, tags []string, left, y, contentW int, px func(int) int) int {
	x := left
	rowY := y
	gap := px(8)
	for _, tag := range tags {
		label := "#" + tag
		tw := uiTextWidth(canvas, label, uiSmallTextFont) + px(20)
		if tw > contentW {
			tw = contentW
		}
		if x > left && x+tw > left+contentW {
			x = left
			rowY += px(34)
		}
		r := walk.Rectangle{X: x, Y: rowY, Width: tw, Height: px(28)}
		draw := r
		draw.Y -= v.scroll
		_ = uiFillRoundRect(canvas, uiColAccentSoft, draw, px(8))
		_ = canvas.DrawTextPixels(label, uiSmallTextFont, uiColAccentText, draw,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
		v.hits = append(v.hits, exploreHit{Rect: r, Kind: exploreHitTag, Tag: tag})
		x += tw + gap
	}
	return rowY + px(28) + px(3)
}

func (v *uiExploreView) paintVotes(canvas *walk.Canvas, bounds walk.Rectangle, left, right int, px func(int) int) int {
	d := v.page.data
	contentW := right - left
	y := px(10)
	y = v.sectionHeader(canvas, "热门投票", fmt.Sprintf("%d 个", len(d.HotVotes)), left, right, y, px)
	y = v.drawVoteRows(canvas, d.HotVotes, left, y, contentW, px, "暂无热门投票。")
	y += px(12)
	y = v.sectionHeader(canvas, "公开投票", fmt.Sprintf("共 %d 个", len(d.AllVotes)), left, right, y, px)
	y = v.drawVoteRows(canvas, d.AllVotes, left, y, contentW, px, "当前没有公开投票。")
	return y + px(12)
}

func (v *uiExploreView) drawVoteRows(canvas *walk.Canvas, votes []clientExploreVote, left, y, contentW int, px func(int) int, empty string) int {
	if len(votes) == 0 {
		_ = canvas.DrawTextPixels(empty, uiBodyFont, uiColMuted,
			walk.Rectangle{X: left, Y: y - v.scroll, Width: contentW, Height: px(32)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		return y + px(36)
	}
	rowH, gap := px(58), px(8)
	for _, vote := range votes {
		r := walk.Rectangle{X: left, Y: y, Width: contentW, Height: rowH}
		draw := r
		draw.Y -= v.scroll
		_ = uiFillRoundRect(canvas, uiColSurface2, draw, px(9))
		_ = uiStrokeRoundRect(canvas, uiColBorder, walk.Rectangle{X: draw.X, Y: draw.Y, Width: draw.Width - 1, Height: draw.Height - 1}, px(9))
		title := vote.Title
		if strings.TrimSpace(title) == "" {
			title = "（无标题投票）"
		}
		_ = canvas.DrawTextPixels(title, uiBodyStrongFont, uiColText,
			walk.Rectangle{X: draw.X + px(14), Y: draw.Y + px(6), Width: draw.Width - px(28), Height: px(24)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		meta := voteTypeText(vote.Type)
		if !vote.CreatedAt.IsZero() {
			meta += "  ·  " + vote.CreatedAt.Local().Format("2006-01-02")
		}
		_ = canvas.DrawTextPixels(meta, uiSmallTextFont, uiColMuted,
			walk.Rectangle{X: draw.X + px(14), Y: draw.Y + px(30), Width: draw.Width - px(28), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft|walk.TextEndEllipsis)
		v.hits = append(v.hits, exploreHit{Rect: r, Kind: exploreHitVote, Vote: vote})
		y += rowH + gap
	}
	return y - gap
}

func (v *uiExploreView) visibleHits() []exploreHit {
	return v.hits
}
