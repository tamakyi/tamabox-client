//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	_ "golang.org/x/image/webp"
)

var defaultImageCache = newImageCache()

type uiImageState uint8

const (
	uiImageLoading uiImageState = iota
	uiImageReady
	uiImageFailed
)

type uiImageStrip struct {
	cw       *walk.CustomWidget
	cache    *imageCache
	syncFn   func(func())
	onOpen   func(index int)
	urls     []string
	states   []uiImageState
	errs     []string
	bitmaps  []*walk.Bitmap
	imgW     []int
	imgH     []int
	hits     []walk.Rectangle
	hitIndex []int
	hover    int
	gen      int
	// 嵌在提问 / 回答卡片里时使用卡片的底色与左右内边距，让图片和正文属于同一张卡片。
	background walk.Color
	padLeft    int
	padRight   int
}

func newUIImageStrip(cache *imageCache, syncFn func(func()), onOpen func(int)) *uiImageStrip {
	if cache == nil {
		cache = defaultImageCache
	}
	return &uiImageStrip{cache: cache, syncFn: syncFn, onOpen: onOpen, hover: -1}
}

func (s *uiImageStrip) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &s.cw,
		MinSize:             declarative.Size{Height: 74},
		MaxSize:             declarative.Size{Height: 74},
		InvalidatesOnResize: true,
		PaintPixels:         s.paintPixels,
		OnMouseDown:         s.onMouseDown,
		OnMouseMove:         s.onMouseMove,
	}
}

func (s *uiImageStrip) clearBitmaps() {
	for i, bmp := range s.bitmaps {
		if bmp != nil {
			bmp.Dispose()
			s.bitmaps[i] = nil
		}
	}
}

func (s *uiImageStrip) SetURLs(urls []string) {
	if s.cw == nil {
		return
	}
	s.clearBitmaps()
	s.gen++
	s.urls = append([]string(nil), urls...)
	s.states = make([]uiImageState, len(urls))
	s.errs = make([]string, len(urls))
	s.bitmaps = make([]*walk.Bitmap, len(urls))
	s.imgW = make([]int, len(urls))
	s.imgH = make([]int, len(urls))
	for i := range s.states {
		s.states[i] = uiImageLoading
	}
	s.hover = -1
	s.hits = nil
	s.hitIndex = nil
	s.cw.Invalidate()
	gen := s.gen
	for i, u := range s.urls {
		go s.loadOne(gen, i, u)
	}
}

func (s *uiImageStrip) loadOne(gen, index int, rawURL string) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	data, err := s.cache.Load(ctx, rawURL)
	if err == nil {
		var img image.Image
		img, _, err = image.Decode(bytes.NewReader(data))
		if err == nil {
			if s.syncFn == nil {
				return
			}
			s.syncFn(func() {
				if gen != s.gen || index < 0 || index >= len(s.states) || s.cw == nil {
					return
				}
				if s.bitmaps[index] != nil {
					return
				}
				bmp, berr := walk.NewBitmapFromImage(img)
				if berr != nil {
					s.states[index] = uiImageFailed
					s.errs[index] = "无法创建预览"
					s.cw.Invalidate()
					return
				}
				s.bitmaps[index] = bmp
				s.imgW[index] = img.Bounds().Dx()
				s.imgH[index] = img.Bounds().Dy()
				s.states[index] = uiImageReady
				s.cw.Invalidate()
			})
			return
		}
	}
	if s.syncFn == nil {
		return
	}
	s.syncFn(func() {
		if gen != s.gen || index < 0 || index >= len(s.states) || s.cw == nil {
			return
		}
		s.states[index] = uiImageFailed
		s.errs[index] = imageLoadErrorText(err)
		s.cw.Invalidate()
	})
}

func imageLoadErrorText(err error) string {
	if err == nil {
		return "加载失败"
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "加载失败"
	}
	runes := []rune(msg)
	if len(runes) > 60 {
		msg = string(runes[:60]) + "…"
	}
	return msg
}

func (s *uiImageStrip) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	if s.cw == nil || len(s.urls) == 0 {
		return nil
	}
	dpi := canvas.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	bg := s.background
	if bg == 0 {
		bg = uiColSurface
	}
	_ = uiFillRect(canvas, bg, bounds)
	const thumb = 60
	cell := px(thumb)
	gap := px(8)
	if cell < 1 {
		return nil
	}
	padL, padR := px(s.padLeft), px(s.padRight)
	available := bounds.Width - padL - padR
	if available < cell {
		available = cell
	}
	maxCells := (available + gap) / (cell + gap)
	if maxCells < 1 {
		maxCells = 1
	}
	count := len(s.urls)
	drawCount := count
	overflow := 0
	if count > maxCells {
		if maxCells == 1 {
			drawCount = 1
			overflow = count
		} else {
			drawCount = maxCells - 1
			overflow = count - drawCount
		}
	}
	s.hits = s.hits[:0]
	s.hitIndex = s.hitIndex[:0]
	x := bounds.X + padL
	y := bounds.Y + px(2)
	for i := 0; i < drawCount; i++ {
		rect := walk.Rectangle{X: x, Y: y, Width: cell, Height: cell}
		if overflow > 0 && i == drawCount-1 && maxCells == 1 {
			s.drawOverflow(canvas, rect, overflow, px)
		} else {
			s.drawCell(canvas, rect, i, px)
		}
		s.hits = append(s.hits, rect)
		s.hitIndex = append(s.hitIndex, i)
		x += cell + gap
	}
	if overflow > 0 && maxCells > 1 {
		rect := walk.Rectangle{X: x, Y: y, Width: cell, Height: cell}
		s.drawOverflow(canvas, rect, overflow, px)
		s.hits = append(s.hits, rect)
		s.hitIndex = append(s.hitIndex, drawCount)
	}
	return nil
}

func (s *uiImageStrip) drawCell(canvas *walk.Canvas, rect walk.Rectangle, i int, px func(int) int) {
	_ = uiFillRoundRect(canvas, uiColSurface2, rect, px(8))
	if s.hover == i {
		_ = uiStrokeRoundRect(canvas, uiColAccent, rect, px(8))
	}
	switch s.states[i] {
	case uiImageReady:
		bmp := s.bitmaps[i]
		if bmp == nil || s.imgW[i] <= 0 || s.imgH[i] <= 0 {
			return
		}
		maxW, maxH := rect.Width-px(4), rect.Height-px(4)
		scale := float64(maxW) / float64(s.imgW[i])
		if yScale := float64(maxH) / float64(s.imgH[i]); yScale < scale {
			scale = yScale
		}
		w := int(float64(s.imgW[i]) * scale)
		h := int(float64(s.imgH[i]) * scale)
		if w < 1 {
			w = 1
		}
		if h < 1 {
			h = 1
		}
		dst := walk.Rectangle{X: rect.X + (rect.Width-w)/2, Y: rect.Y + (rect.Height-h)/2, Width: w, Height: h}
		_ = canvas.DrawImageStretchedPixels(bmp, dst)
	case uiImageFailed:
		_ = canvas.DrawTextPixels("无法预览", uiMicroFont, uiColMuted, rect,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
	default:
		_ = canvas.DrawTextPixels("加载中…", uiMicroFont, uiColMuted, rect,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
	}
}

func (s *uiImageStrip) drawOverflow(canvas *walk.Canvas, rect walk.Rectangle, n int, px func(int) int) {
	_ = uiFillRoundRect(canvas, uiColAccentSoft, rect, px(8))
	_ = uiStrokeRoundRect(canvas, uiColAccentMark, rect, px(8))
	_ = canvas.DrawTextPixels(fmt.Sprintf("+%d", n), uiHeadingFont, uiColAccentText, rect,
		walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
}

func (s *uiImageStrip) onMouseMove(x, y int, _ walk.MouseButton) {
	hover := -1
	for i, r := range s.hits {
		if uiPointInRect(x, y, r) {
			hover = s.hitIndex[i]
			break
		}
	}
	if hover != s.hover {
		s.hover = hover
		if s.cw != nil {
			s.cw.Invalidate()
		}
	}
}

func (s *uiImageStrip) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton {
		return
	}
	for i, r := range s.hits {
		if !uiPointInRect(x, y, r) {
			continue
		}
		idx := s.hitIndex[i]
		if s.onOpen != nil {
			s.onOpen(idx)
		} else if idx >= 0 && idx < len(s.urls) {
			openURLs([]string{s.urls[idx]})
		}
		return
	}
}

// ---- 图片预览窗口 ----

type uiImagePreviewPane struct {
	cw             *walk.CustomWidget
	cache          *imageCache
	urls           []string
	index          int
	bitmap         *walk.Bitmap
	imgW           int
	imgH           int
	loading        bool
	errText        string
	gen            int
	syncFn         func(func())
	onIndexChanged func()
}

func (p *uiImagePreviewPane) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &p.cw,
		StretchFactor:       1,
		MinSize:             declarative.Size{Width: 360, Height: 260},
		InvalidatesOnResize: true,
		PaintPixels:         p.paintPixels,
	}
}

func (p *uiImagePreviewPane) replaceBitmap(bmp *walk.Bitmap) {
	if p.bitmap != nil {
		p.bitmap.Dispose()
	}
	p.bitmap = bmp
}

func (p *uiImagePreviewPane) show(index int) {
	if index < 0 || index >= len(p.urls) || p.cw == nil {
		return
	}
	p.index = index
	p.gen++
	gen := p.gen
	p.loading = true
	p.errText = ""
	p.replaceBitmap(nil)
	p.imgW, p.imgH = 0, 0
	p.cw.Invalidate()
	if p.onIndexChanged != nil {
		p.onIndexChanged()
	}
	rawURL := p.urls[index]
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		data, err := p.cache.Load(ctx, rawURL)
		var img image.Image
		if err == nil {
			img, _, err = image.Decode(bytes.NewReader(data))
		}
		if p.syncFn == nil {
			return
		}
		p.syncFn(func() {
			if gen != p.gen || p.cw == nil {
				return
			}
			p.loading = false
			if err != nil {
				p.errText = imageLoadErrorText(err)
				p.cw.Invalidate()
				return
			}
			bmp, berr := walk.NewBitmapFromImage(img)
			if berr != nil {
				p.errText = "无法创建图片预览：" + berr.Error()
				p.cw.Invalidate()
				return
			}
			p.replaceBitmap(bmp)
			p.imgW = img.Bounds().Dx()
			p.imgH = img.Bounds().Dy()
			p.cw.Invalidate()
		})
	}()
}

func (p *uiImagePreviewPane) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	dark := walk.RGB(12, 16, 22)
	_ = uiFillRect(canvas, dark, bounds)
	if p.cw == nil {
		return nil
	}
	dpi := canvas.DPI()
	px := func(v int) int { return walk.IntFrom96DPI(v, dpi) }
	if p.bitmap != nil && p.imgW > 0 && p.imgH > 0 && !p.loading {
		pad := px(22)
		availW := bounds.Width - pad*2
		availH := bounds.Height - pad*2
		if availW > 0 && availH > 0 {
			scale := float64(availW) / float64(p.imgW)
			if ys := float64(availH) / float64(p.imgH); ys < scale {
				scale = ys
			}
			w := int(float64(p.imgW) * scale)
			h := int(float64(p.imgH) * scale)
			if w < 1 {
				w = 1
			}
			if h < 1 {
				h = 1
			}
			dst := walk.Rectangle{X: bounds.X + (bounds.Width-w)/2, Y: bounds.Y + (bounds.Height-h)/2, Width: w, Height: h}
			_ = canvas.DrawImageStretchedPixels(p.bitmap, dst)
		}
		return nil
	}
	textColor := walk.RGB(235, 240, 247)
	muted := walk.RGB(159, 172, 188)
	if p.loading {
		_ = canvas.DrawTextPixels("正在加载图片…", uiBodyFont, textColor, bounds,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
		return nil
	}
	_ = canvas.DrawTextPixels("图片加载失败", uiBodyFont, textColor, bounds,
		walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
	if p.errText != "" {
		errRect := bounds
		errRect.Y += px(28)
		_ = canvas.DrawTextPixels(p.errText, uiSmallTextFont, muted, errRect,
			walk.TextSingleLine|walk.TextVCenter|walk.TextCenter|walk.TextEndEllipsis)
	}
	return nil
}

// showUIImageViewer 打开应用内图片预览。owner 可以为主窗口；cache 为空时用全局缓存。
func showUIImageViewer(owner walk.Form, app *mainApp, cache *imageCache, urls []string, start int) {
	if len(urls) == 0 {
		return
	}
	if cache == nil {
		cache = defaultImageCache
	}
	if start < 0 {
		start = 0
	}
	if start >= len(urls) {
		start = len(urls) - 1
	}
	pane := &uiImagePreviewPane{cache: cache, urls: append([]string(nil), urls...), loading: true}
	var dlg *walk.Dialog
	var prevBtn, nextBtn, openBtn, closeBtn *walk.PushButton
	updateChrome := func() {
		if dlg == nil || dlg.Handle() == 0 {
			return
		}
		_ = dlg.SetTitle(fmt.Sprintf("图片预览 · %d / %d", pane.index+1, len(pane.urls)))
		if prevBtn != nil {
			prevBtn.SetEnabled(pane.index > 0)
		}
		if nextBtn != nil {
			nextBtn.SetEnabled(pane.index+1 < len(pane.urls))
		}
	}
	err := declarative.Dialog{
		AssignTo:   &dlg,
		Title:      "图片预览",
		Size:       declarative.Size{Width: 940, Height: 720},
		MinSize:    declarative.Size{Width: 600, Height: 440},
		Font:       uiFont,
		Background: declarative.SolidColorBrush{Color: walk.RGB(12, 16, 22)},
		Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
		Children: []declarative.Widget{
			pane.widget(),
			declarative.Composite{
				Background: declarative.SolidColorBrush{Color: walk.RGB(22, 28, 38)},
				Layout:     declarative.HBox{Alignment: declarative.AlignHNearVCenter, Margins: declarative.Margins{Left: 16, Top: 10, Right: 16, Bottom: 12}, Spacing: 8},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &prevBtn, Text: "‹ 上一张", MinSize: declarative.Size{Width: 88, Height: 32}},
					declarative.PushButton{AssignTo: &nextBtn, Text: "下一张 ›", MinSize: declarative.Size{Width: 88, Height: 32}},
					declarative.PushButton{AssignTo: &openBtn, Text: "用浏览器打开", MinSize: declarative.Size{Width: 108, Height: 32}},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &closeBtn, Text: "关闭", MinSize: declarative.Size{Width: 72, Height: 32}},
				},
			},
		},
	}.Create(owner)
	if err != nil {
		showMessageBox(appTitle, "无法打开图片预览："+err.Error())
		return
	}
	if app != nil {
		app.registerDialog(dlg)
		defer app.unregisterDialog(dlg)
	}
	uiThemeNativeControls(dlg.Handle())
	pane.syncFn = dlg.Synchronize
	pane.onIndexChanged = updateChrome
	uiStyleButton(prevBtn, uiButtonOutline)
	uiStyleButton(nextBtn, uiButtonOutline)
	uiStyleButton(openBtn, uiButtonOutline)
	uiStyleButton(closeBtn, uiButtonOutline)
	prevBtn.Clicked().Attach(func() { pane.show(pane.index - 1) })
	nextBtn.Clicked().Attach(func() { pane.show(pane.index + 1) })
	openBtn.Clicked().Attach(func() {
		if pane.index >= 0 && pane.index < len(pane.urls) {
			openURLs([]string{pane.urls[pane.index]})
		}
	})
	closeBtn.Clicked().Attach(func() { dlg.Close(0) })
	updateChrome()
	// 等模态消息循环启动后再派发第一次加载，确保 dlg.Synchronize 能安全回到 UI 线程。
	go func() {
		time.Sleep(40 * time.Millisecond)
		if dlg.Handle() != 0 {
			dlg.Synchronize(func() { pane.show(start) })
		}
	}()
	dlg.Run()
	pane.replaceBitmap(nil)
}
