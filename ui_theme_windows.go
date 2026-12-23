//go:build windows

package main

import (
	"sync"
	"syscall"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// 与主站 base.css 同一套浅色令牌：纸面、墨色文字、细线、克制的主色点缀。
// 客户端不复制主站的插画/主题资产，只沿用它的排版与层级。
var (
	uiColBg           = walk.RGB(247, 248, 250) // --tb-bg
	uiColSidebar      = walk.RGB(247, 248, 250) // 侧栏与纸面同色，靠细线分区
	uiColSurface      = walk.RGB(255, 255, 255) // --tb-surface
	uiColSurface2     = walk.RGB(244, 246, 248) // --tb-surface-2
	uiColSurfaceHover = walk.RGB(243, 247, 255) // --tb-surface-hover
	uiColBorder       = walk.RGB(232, 234, 238) // --tb-border
	uiColBorderStrong = walk.RGB(214, 220, 228)
	uiColText         = walk.RGB(31, 35, 41)    // --tb-text
	uiColSecondary    = walk.RGB(92, 99, 112)   // --tb-text-secondary
	uiColMuted        = walk.RGB(99, 106, 118)  // --tb-text-muted
	uiColAccent       = walk.RGB(14, 111, 208)  // --tb-primary
	uiColAccentText   = walk.RGB(25, 91, 153)   // 浅底上的主色文字，保持 AA 对比度
	uiColAccentSoft   = walk.RGB(233, 242, 252) // 主色浅底
	uiColAccentMark   = walk.RGB(204, 226, 249)
	uiColSuccessMark  = walk.RGB(190, 224, 203) // 回答卡片的浅绿描边
	uiColHover        = walk.RGB(241, 243, 246)
	uiColInk          = walk.RGB(31, 35, 41)
	uiColInkHover     = walk.RGB(64, 69, 77)
	uiColInkPressed   = walk.RGB(48, 52, 59)
	uiColDanger       = walk.RGB(163, 40, 31)   // --tb-danger-text
	uiColDangerSoft   = walk.RGB(253, 236, 234) // --tb-danger-weak
	uiColDangerSolid  = walk.RGB(207, 53, 80)
	uiColSuccess      = walk.RGB(31, 107, 58)   // --tb-success-text
	uiColSuccessSoft  = walk.RGB(233, 246, 238) // --tb-success-weak
	uiColWarn         = walk.RGB(138, 83, 0)    // --tb-warn-text
	uiColWarnSoft     = walk.RGB(255, 246, 229) // --tb-warn-weak
	uiColBadge        = walk.RGB(14, 111, 208)
)

const (
	uiFontFamily = "Microsoft YaHei UI"
	uiFontLatin  = "Segoe UI"
)

// declarative 字体供原生控件使用；自绘控件使用下面的 *walk.Font。
var (
	uiFont        = declarative.Font{PointSize: 10, Family: uiFontFamily}
	uiSmallFont   = declarative.Font{PointSize: 9, Family: uiFontFamily}
	uiBoldFont    = declarative.Font{PointSize: 10, Family: uiFontFamily, Bold: true}
	uiSectionFont = declarative.Font{PointSize: 11, Family: uiFontFamily, Bold: true}
	uiDisplayFont = declarative.Font{PointSize: 22, Family: uiFontFamily, Bold: true}
	uiTitleFont   = declarative.Font{PointSize: 16, Family: uiFontFamily, Bold: true}
	uiEyebrowFont = declarative.Font{PointSize: 8, Family: uiFontLatin, Bold: true}
)

var (
	uiThemeFontOnce sync.Once

	// 主站编辑式层级：超大标题、页标题、小节标题、正文、辅助文字、眉题。
	uiHeroFont        *walk.Font
	uiPageTitleFont   *walk.Font
	uiDialogTitleFont *walk.Font
	uiHeadingFont     *walk.Font
	uiBodyFont        *walk.Font
	uiBodyStrongFont  *walk.Font
	uiSmallTextFont   *walk.Font
	uiMicroFont       *walk.Font
	uiMicroBoldFont   *walk.Font
	uiIndexFont       *walk.Font
	uiBrandFont       *walk.Font
	uiAccountFont     *walk.Font
	uiBadgeFont       *walk.Font
)

func initUIThemeFonts() {
	uiThemeFontOnce.Do(func() {
		uiHeroFont, _ = walk.NewFont(uiFontFamily, 26, walk.FontBold)
		uiPageTitleFont, _ = walk.NewFont(uiFontFamily, 23, walk.FontBold)
		uiDialogTitleFont, _ = walk.NewFont(uiFontFamily, 18, walk.FontBold)
		uiHeadingFont, _ = walk.NewFont(uiFontFamily, 11, walk.FontBold)
		uiBodyFont, _ = walk.NewFont(uiFontFamily, 10, 0)
		uiBodyStrongFont, _ = walk.NewFont(uiFontFamily, 10, walk.FontBold)
		uiSmallTextFont, _ = walk.NewFont(uiFontFamily, 9, 0)
		uiMicroFont, _ = walk.NewFont(uiFontFamily, 8, 0)
		uiMicroBoldFont, _ = walk.NewFont(uiFontFamily, 8, walk.FontBold)
		uiIndexFont, _ = walk.NewFont(uiFontLatin, 8, walk.FontBold)
		uiBrandFont, _ = walk.NewFont(uiFontFamily, 18, walk.FontBold)
		uiAccountFont, _ = walk.NewFont(uiFontFamily, 11, walk.FontBold)
		uiBadgeFont, _ = walk.NewFont(uiFontLatin, 8, walk.FontBold)
	})
}

func uiThemeBgBrush() declarative.Brush {
	return declarative.SolidColorBrush{Color: uiColBg}
}

func uiThemeSurfaceBrush() declarative.Brush {
	return declarative.SolidColorBrush{Color: uiColSurface}
}

func uiThemeSidebarBrush() declarative.Brush {
	return declarative.SolidColorBrush{Color: uiColSidebar}
}

func uiColorLabel(lbl *walk.Label, c walk.Color) {
	if lbl != nil {
		lbl.SetTextColor(c)
	}
}

func uiFillRect(canvas *walk.Canvas, color walk.Color, bounds walk.Rectangle) error {
	brush, err := walk.NewSolidColorBrush(color)
	if err != nil {
		return err
	}
	defer brush.Dispose()
	return canvas.FillRectanglePixels(brush, bounds)
}

func uiFillRoundRect(canvas *walk.Canvas, color walk.Color, bounds walk.Rectangle, radius int) error {
	brush, err := walk.NewSolidColorBrush(color)
	if err != nil {
		return err
	}
	defer brush.Dispose()
	return canvas.FillRoundedRectanglePixels(brush, bounds, walk.Size{Width: radius, Height: radius})
}

func uiStrokeRoundRect(canvas *walk.Canvas, color walk.Color, bounds walk.Rectangle, radius int) error {
	pen, err := walk.NewCosmeticPen(walk.PenSolid, color)
	if err != nil {
		return err
	}
	defer pen.Dispose()
	return canvas.DrawRoundedRectanglePixels(pen, bounds, walk.Size{Width: radius, Height: radius})
}

func uiDrawLine(canvas *walk.Canvas, color walk.Color, x1, y1, x2, y2 int) error {
	pen, err := walk.NewCosmeticPen(walk.PenSolid, color)
	if err != nil {
		return err
	}
	defer pen.Dispose()
	return canvas.DrawLinePixels(pen, walk.Point{X: x1, Y: y1}, walk.Point{X: x2, Y: y2})
}

type uiMeasureFontKey struct {
	family string
	point  int
	dpi    int
	bold   bool
}

var uiMeasureFonts sync.Map // uiMeasureFontKey -> win.HFONT

// uiMeasureTextFont 为自绘文本的宽度测量创建同规格的 GDI 字体并缓存。
// walk.Canvas.MeasureTextPixels 会强制带 DT_WORDBREAK，单行文本会返回整个边界宽度，
// 因此徽章/高亮底纹的宽度改用 GetTextExtentPoint32 精确测量。
func uiMeasureTextFont(canvas *walk.Canvas, font *walk.Font) win.HFONT {
	key := uiMeasureFontKey{family: font.Family(), point: font.PointSize(), dpi: canvas.DPI(), bold: font.Bold()}
	if v, ok := uiMeasureFonts.Load(key); ok {
		return v.(win.HFONT)
	}
	var lf win.LOGFONT
	lf.LfHeight = -int32(float64(font.PointSize())*float64(key.dpi)/72.0 + 0.5)
	lf.LfWeight = 400
	if key.bold {
		lf.LfWeight = 700
	}
	lf.LfCharSet = win.DEFAULT_CHARSET
	lf.LfOutPrecision = win.OUT_TT_PRECIS
	lf.LfClipPrecision = win.CLIP_DEFAULT_PRECIS
	lf.LfQuality = win.CLEARTYPE_QUALITY
	lf.LfPitchAndFamily = win.DEFAULT_PITCH | win.FF_DONTCARE
	face := syscall.StringToUTF16(key.family)
	copy(lf.LfFaceName[:], face)
	h := win.CreateFontIndirect(&lf)
	if h == 0 {
		return 0
	}
	actual, _ := uiMeasureFonts.LoadOrStore(key, h)
	if actual != h {
		win.DeleteObject(win.HGDIOBJ(h))
	}
	return actual.(win.HFONT)
}

// uiTextWidth 返回单行文本在指定字体下的像素宽度，供自绘标签/徽章排版。
func uiTextWidth(canvas *walk.Canvas, text string, font *walk.Font) int {
	if text == "" || font == nil {
		return 0
	}
	hfont := uiMeasureTextFont(canvas, font)
	if hfont == 0 {
		return len([]rune(text)) * 8
	}
	hdc := canvas.HDC()
	old := win.SelectObject(hdc, win.HGDIOBJ(hfont))
	defer win.SelectObject(hdc, old)
	utf16 := syscall.StringToUTF16(text)
	var sz win.SIZE
	if !win.GetTextExtentPoint32(hdc, &utf16[0], int32(len(utf16)-1), &sz) {
		return len([]rune(text)) * 8
	}
	return int(sz.CX)
}

func itoaInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

var (
	uiProcCreateRoundRectRgn = uiGDI32DLL.NewProc("CreateRoundRectRgn")
	uiProcSetWindowRgn       = uiUser32DLL.NewProc("SetWindowRgn")
)

// uiRoundComposite 给普通容器（如提问/回答卡片）套一个圆角窗口区域。
// 圆角由父容器统一裁剪，卡片里的正文与图片就属于同一张卡片。
func uiRoundComposite(c *walk.Composite, radius int) {
	if c == nil {
		return
	}
	bounds := c.ClientBoundsPixels()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return
	}
	diameter := uintptr(walk.IntFrom96DPI(radius, c.DPI()) * 2)
	if diameter < 2 {
		diameter = 2
	}
	rgn, _, _ := uiProcCreateRoundRectRgn.Call(0, 0, uintptr(bounds.Width+1), uintptr(bounds.Height+1), diameter, diameter)
	if rgn != 0 {
		uiProcSetWindowRgn.Call(uintptr(c.Handle()), rgn, 1)
	}
}
