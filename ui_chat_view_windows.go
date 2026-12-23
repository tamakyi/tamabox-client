//go:build windows

package main

import (
	"bytes"
	"context"
	"image"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

type chatImageEntry struct {
	state uiImageState
	bmp   *walk.Bitmap
	err   string
}

type chatDrawMessage struct {
	Mine       bool
	Sender     string
	Time       string
	Lines      []string
	Blocked    bool
	Bubble     walk.Rectangle
	ImageURLs  []string
	ImageRects []walk.Rectangle
}

type chatLayout struct {
	Width  int
	DPI    int
	Height int
	Msgs   []chatDrawMessage
}

// uiChatView 是自绘的私聊记录控件。每条消息仍然以气泡显示，但图片会像主站网页端
// 一样直接显示在气泡里（走磁盘缓存），点击后打开应用内预览。
type uiChatView struct {
	cw         *walk.CustomWidget
	cache      *imageCache
	syncFn     func(func())
	onOpen     func(urls []string, index int)
	messages   []clientChatMessage
	images     map[string]*chatImageEntry
	imageOrder []string
	layout     *chatLayout
	dirty      bool
	scroll     int
	maxScroll  int
	gen        int
	wheelBound bool
}

func newUIChatView(cache *imageCache, syncFn func(func()), onOpen func([]string, int)) *uiChatView {
	if cache == nil {
		cache = defaultImageCache
	}
	return &uiChatView{cache: cache, syncFn: syncFn, onOpen: onOpen, images: map[string]*chatImageEntry{}, dirty: true}
}

func (v *uiChatView) widget() declarative.CustomWidget {
	return declarative.CustomWidget{
		AssignTo:            &v.cw,
		MinSize:             declarative.Size{Height: 220},
		StretchFactor:       1,
		InvalidatesOnResize: true,
		PaintPixels:         v.paintPixels,
		OnMouseDown:         v.onMouseDown,
	}
}

func (v *uiChatView) disposeImages() {
	for _, e := range v.images {
		if e != nil && e.bmp != nil {
			e.bmp.Dispose()
		}
	}
}

func (v *uiChatView) SetMessages(messages []clientChatMessage) {
	if v.cw == nil {
		return
	}
	v.disposeImages()
	v.gen++
	gen := v.gen
	v.messages = append([]clientChatMessage(nil), messages...)
	v.images = map[string]*chatImageEntry{}
	v.imageOrder = nil
	v.layout = nil
	v.dirty = true
	v.scroll = 0
	v.maxScroll = 0
	seen := map[string]bool{}
	for _, m := range v.messages {
		if m.Blocked {
			continue
		}
		for _, u := range m.Images {
			u = strings.TrimSpace(u)
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			v.imageOrder = append(v.imageOrder, u)
			v.images[u] = &chatImageEntry{state: uiImageLoading}
		}
	}
	for _, u := range v.imageOrder {
		go v.loadImage(gen, u)
	}
	v.bindWheel()
	_ = v.cw.Invalidate()
}

func (v *uiChatView) loadImage(gen int, rawURL string) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	data, err := v.cache.Load(ctx, rawURL)
	var img image.Image
	if err == nil {
		img, _, err = image.Decode(bytes.NewReader(data))
	}
	if v.syncFn == nil {
		return
	}
	v.syncFn(func() {
		if gen != v.gen || v.cw == nil {
			return
		}
		e := v.images[rawURL]
		if e == nil {
			return
		}
		if err != nil {
			e.state = uiImageFailed
			e.err = imageLoadErrorText(err)
			_ = v.cw.Invalidate()
			return
		}
		bmp, berr := walk.NewBitmapFromImage(img)
		if berr != nil {
			e.state = uiImageFailed
			e.err = "无法创建预览"
			_ = v.cw.Invalidate()
			return
		}
		e.bmp = bmp
		e.state = uiImageReady
		_ = v.cw.Invalidate()
	})
}

func (v *uiChatView) bindWheel() {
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
		step := walk.IntFrom96DPI(54, v.cw.DPI())
		v.scroll -= delta * step / 120
		v.clampScroll()
		_ = v.cw.Invalidate()
	})
}

func (v *uiChatView) clampScroll() {
	if v.scroll < 0 {
		v.scroll = 0
	}
	if v.scroll > v.maxScroll {
		v.scroll = v.maxScroll
	}
}

func chatWrapText(canvas *walk.Canvas, text string, font *walk.Font, maxW int) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var out []string
	for _, para := range strings.Split(text, "\n") {
		if para == "" {
			out = append(out, "")
			continue
		}
		cur := ""
		curW := 0
		flush := func() {
			cur = strings.TrimRight(cur, " ")
			out = append(out, cur)
			cur = ""
			curW = 0
		}
		for _, unit := range mdSplitUnits(para) {
			if unit == " " && curW == 0 {
				continue
			}
			uw := uiTextWidth(canvas, unit, font)
			if curW > 0 && curW+uw > maxW {
				flush()
				if unit == " " {
					continue
				}
			}
			if uw > maxW && curW == 0 {
				for _, rr := range unit {
					part := string(rr)
					pw := uiTextWidth(canvas, part, font)
					if curW+pw > maxW && curW > 0 {
						flush()
					}
					cur += part
					curW += pw
				}
				continue
			}
			cur += unit
			curW += uw
		}
		flush()
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

func (v *uiChatView) onMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton || v.cw == nil || v.layout == nil {
		return
	}
	for _, m := range v.layout.Msgs {
		for i, r := range m.ImageRects {
			r.Y += -v.scroll
			if uiPointInRect(x, y, r) && i < len(m.ImageURLs) {
				url := m.ImageURLs[i]
				idx := -1
				for j, u := range v.imageOrder {
					if u == url {
						idx = j
						break
					}
				}
				if idx < 0 {
					idx = 0
				}
				if v.onOpen != nil {
					v.onOpen(v.imageOrder, idx)
				} else {
					openURLs([]string{url})
				}
				return
			}
		}
	}
	_ = v.cw.SetFocus()
}

func (v *uiChatView) paintPixels(canvas *walk.Canvas, bounds walk.Rectangle) error {
	initUIThemeFonts()
	_ = uiFillRect(canvas, uiColSurface, bounds)
	if v.cw == nil {
		return nil
	}
	v.ensureLayout(canvas, bounds.Width)
	if v.layout == nil {
		return nil
	}
	v.maxScroll = v.layout.Height - bounds.Height
	v.clampScroll()
	dpi := canvas.DPI()
	px := func(n int) int { return walk.IntFrom96DPI(n, dpi) }

	for _, m := range v.layout.Msgs {
		bub := m.Bubble
		bub.Y += bounds.Y - v.scroll
		if bub.Y+bub.Height < bounds.Y {
			continue
		}
		if bub.Y > bounds.Y+bounds.Height {
			break
		}
		bubColor := uiColSurface2
		if m.Mine {
			bubColor = uiColAccentSoft
		}
		_ = uiFillRoundRect(canvas, bubColor, bub, px(10))
		pad := px(12)
		whoColor := uiColSecondary
		if m.Mine {
			whoColor = uiColAccentText
		}
		_ = canvas.DrawTextPixels(m.Sender, uiBodyStrongFont, whoColor,
			walk.Rectangle{X: bub.X + pad, Y: bub.Y + pad - px(2), Width: bub.Width - pad*2, Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		timeW := uiTextWidth(canvas, m.Time, uiMicroFont)
		_ = canvas.DrawTextPixels(m.Time, uiMicroFont, uiColMuted,
			walk.Rectangle{X: bub.X + bub.Width - pad - timeW - px(2), Y: bub.Y + pad - px(2), Width: timeW + px(4), Height: px(20)},
			walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
		y := bub.Y + pad + px(20) + px(3)
		textColor := uiColText
		if m.Blocked {
			textColor = uiColMuted
		}
		for _, line := range m.Lines {
			if line != "" {
				_ = canvas.DrawTextPixels(line, uiBodyFont, textColor,
					walk.Rectangle{X: bub.X + pad, Y: y, Width: bub.Width - pad*2 + px(2), Height: px(22)},
					walk.TextSingleLine|walk.TextVCenter|walk.TextLeft)
			}
			y += px(22)
		}
		if len(m.ImageRects) > 0 {
			y += px(3)
			for i, r := range m.ImageRects {
				r.Y += bounds.Y - v.scroll
				if r.Y+r.Height < bounds.Y || r.Y > bounds.Y+bounds.Height {
					continue
				}
				_ = uiFillRoundRect(canvas, uiColSurface, r, px(7))
				url := ""
				if i < len(m.ImageURLs) {
					url = m.ImageURLs[i]
				}
				e := v.images[url]
				if e != nil && e.state == uiImageReady && e.bmp != nil {
					sz := e.bmp.Size()
					if sz.Width > 0 && sz.Height > 0 {
						scale := float64(r.Width-px(6)) / float64(sz.Width)
						if ys := float64(r.Height-px(6)) / float64(sz.Height); ys < scale {
							scale = ys
						}
						w := int(float64(sz.Width) * scale)
						h := int(float64(sz.Height) * scale)
						if w < 1 {
							w = 1
						}
						if h < 1 {
							h = 1
						}
						dst := walk.Rectangle{X: r.X + (r.Width-w)/2, Y: r.Y + (r.Height-h)/2, Width: w, Height: h}
						_ = canvas.DrawImageStretchedPixels(e.bmp, dst)
					}
				} else {
					text := "加载中…"
					if e != nil && e.state == uiImageFailed {
						text = "无法预览"
					}
					_ = canvas.DrawTextPixels(text, uiSmallTextFont, uiColMuted, r,
						walk.TextSingleLine|walk.TextVCenter|walk.TextCenter)
				}
			}
		}
	}
	if v.maxScroll > 0 {
		trackX := bounds.X + bounds.Width - px(7)
		trackY := bounds.Y + px(2)
		trackH := bounds.Height - px(4)
		if trackH >= px(8) {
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
	}
	return nil
}

func (v *uiChatView) ensureLayout(canvas *walk.Canvas, width int) {
	dpi := canvas.DPI()
	if !v.dirty && v.layout != nil && v.layout.Width == width && v.layout.DPI == dpi {
		return
	}
	v.layout = layoutChat(canvas, width, dpi, v.messages)
	v.dirty = false
}

func layoutChat(canvas *walk.Canvas, width, dpi int, messages []clientChatMessage) *chatLayout {
	px := func(n int) int { return walk.IntFrom96DPI(n, dpi) }
	l := &chatLayout{Width: width, DPI: dpi}
	maxBubble := (width - px(20)) * 3 / 4
	if maxBubble < px(180) {
		maxBubble = width - px(20)
	}
	if maxBubble < px(100) {
		maxBubble = px(100)
	}
	pad := px(12)
	thumbW, thumbH := px(156), px(112)
	y := px(6)
	for _, msg := range messages {
		mine := msg.Mine
		lines := []string{}
		if msg.Blocked {
			lines = []string{"（对方消息已被拉黑隐藏）"}
		} else {
			if strings.TrimSpace(msg.Content) != "" {
				lines = chatWrapText(canvas, msg.Content, uiBodyFont, maxBubble-pad*2)
			} else if len(msg.Images) == 0 {
				lines = []string{"（无内容）"}
			}
		}
		maxLineW := 0
		for _, line := range lines {
			if w := uiTextWidth(canvas, line, uiBodyFont); w > maxLineW {
				maxLineW = w
			}
		}
		imgs := []string{}
		if !msg.Blocked {
			for _, u := range msg.Images {
				if strings.TrimSpace(u) != "" {
					imgs = append(imgs, strings.TrimSpace(u))
				}
			}
		}
		contentW := maxLineW
		if len(imgs) > 0 && thumbW > contentW {
			contentW = thumbW
		}
		bubbleW := contentW + pad*2
		if bubbleW < px(150) {
			bubbleW = px(150)
		}
		if bubbleW > maxBubble {
			bubbleW = maxBubble
		}
		// 先计算气泡高度；文字行和图片都是内部的纵向堆叠。
		innerY := pad + px(20) + px(3)
		innerY += len(lines) * px(22)
		if len(imgs) > 0 {
			innerY += px(3)
			innerY += len(imgs) * (thumbH + px(6))
		}
		bubbleH := innerY + pad - px(6)
		if bubbleH < px(40) {
			bubbleH = px(40)
		}
		bubbleX := px(10)
		if mine {
			bubbleX = width - px(10) - bubbleW
		}
		bubble := walk.Rectangle{X: bubbleX, Y: y, Width: bubbleW, Height: bubbleH}
		dm := chatDrawMessage{Mine: mine, Sender: "对方", Time: msg.CreatedAt.Local().Format("2006-01-02 15:04"), Lines: lines, Blocked: msg.Blocked, Bubble: bubble, ImageURLs: imgs}
		if mine {
			dm.Sender = "我"
		}
		imgY := y + pad + px(20) + px(3) + len(lines)*px(22)
		if len(imgs) > 0 {
			imgY += px(3)
			for range imgs {
				dm.ImageRects = append(dm.ImageRects, walk.Rectangle{X: bubbleX + pad, Y: imgY, Width: thumbW, Height: thumbH})
				imgY += thumbH + px(6)
			}
		}
		l.Msgs = append(l.Msgs, dm)
		y += bubbleH + px(10)
	}
	l.Height = y + px(6)
	return l
}
