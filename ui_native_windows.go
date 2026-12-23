//go:build windows

package main

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
)

// 原生 Button / ComboBox 的轻量子类化绘制。
// 不改句柄、不改事件：点击、键盘、禁用态仍走 Win32 与 walk 原有逻辑，
// 只接管 WM_PAINT / WM_ERASEBKGND，让原生控件与主站的纸面按钮、下拉框一致。

type uiButtonKind int

const (
	uiButtonOutline uiButtonKind = iota
	uiButtonInk
	uiButtonGhost
	uiButtonDanger
)

type uiNativeControl struct {
	button  bool
	combo   bool
	hover   bool
	pressed bool
	kind    uiButtonKind
}

var (
	uiUser32DLL   = syscall.NewLazyDLL("user32.dll")
	uiGDI32DLL    = syscall.NewLazyDLL("gdi32.dll")
	uiComctl32DLL = syscall.NewLazyDLL("comctl32.dll")

	uiProcGetWindowText       = uiUser32DLL.NewProc("GetWindowTextW")
	uiProcGetWindowTextLength = uiUser32DLL.NewProc("GetWindowTextLengthW")
	uiProcCreateSolidBrush    = uiGDI32DLL.NewProc("CreateSolidBrush")
	uiProcCreatePen           = uiGDI32DLL.NewProc("CreatePen")
	uiProcPatBlt              = uiGDI32DLL.NewProc("PatBlt")
	uiProcSetWindowSubclass   = uiComctl32DLL.NewProc("SetWindowSubclass")
	uiProcDefSubclassProc     = uiComctl32DLL.NewProc("DefSubclassProc")

	uiNativeControls sync.Map // win.HWND -> *uiNativeControl
	uiButtonKinds    sync.Map // win.HWND -> uiButtonKind
)

const uiNativeSubclassID = 0x54424E31

var (
	uiNativeSubclassCallback = syscall.NewCallback(uiNativeSubclassProc)
	uiNativeEnumCallback     = syscall.NewCallback(uiNativeEnumChild)
)

func uiNativeEnumChild(hwnd, _ uintptr) uintptr {
	uiInstallNativeControl(win.HWND(hwnd))
	return 1
}

// uiThemeNativeControls 为窗口内所有原生按钮与下拉框安装自绘子类。
// 在 Form.Create 之后、显示之前调用。
func uiThemeNativeControls(root win.HWND) {
	if root == 0 {
		return
	}
	win.EnumChildWindows(root, uiNativeEnumCallback, 0)
}

func uiInstallNativeControl(hwnd win.HWND) {
	if _, exists := uiNativeControls.Load(hwnd); exists {
		return
	}
	var buf [64]uint16
	n, _ := win.GetClassName(hwnd, &buf[0], len(buf))
	className := syscall.UTF16ToString(buf[:n])
	style := uint32(win.GetWindowLong(hwnd, win.GWL_STYLE))
	st := &uiNativeControl{}
	switch className {
	case "Button":
		typ := style & 0x0F
		if typ != win.BS_PUSHBUTTON && typ != win.BS_DEFPUSHBUTTON {
			return
		}
		st.button = true
		if v, ok := uiButtonKinds.Load(hwnd); ok {
			st.kind = v.(uiButtonKind)
		} else {
			st.kind = uiButtonOutline
		}
	case "ComboBox":
		if style&0x0F != win.CBS_DROPDOWNLIST {
			return
		}
		st.combo = true
	default:
		return
	}
	uiNativeControls.Store(hwnd, st)
	ok, _, _ := uiProcSetWindowSubclass.Call(uintptr(hwnd), uiNativeSubclassCallback, uiNativeSubclassID, 0)
	if ok == 0 {
		uiNativeControls.Delete(hwnd)
		return
	}
	win.InvalidateRect(hwnd, nil, false)
}

// uiStyleButton 设置按钮语义。必须在 uiThemeNativeControls 之前或之后均可调用；
// 默认所有普通按钮都是中性描边（Outline）。
func uiStyleButton(btn interface{ Handle() win.HWND }, kind uiButtonKind) {
	if btn == nil {
		return
	}
	hwnd := btn.Handle()
	if hwnd == 0 {
		return
	}
	uiButtonKinds.Store(hwnd, kind)
	if v, ok := uiNativeControls.Load(hwnd); ok {
		if st, ok := v.(*uiNativeControl); ok && st.button {
			st.kind = kind
			win.InvalidateRect(hwnd, nil, false)
		}
	}
}

func uiNativeDef(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	res, _, _ := uiProcDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return res
}

func uiNativeInvalidate(hwnd win.HWND) {
	win.InvalidateRect(hwnd, nil, false)
}

func uiNativeSubclassProc(hwndU uintptr, msg uint32, wParam, lParam, _, _ uintptr) uintptr {
	hwnd := win.HWND(hwndU)
	v, ok := uiNativeControls.Load(hwnd)
	if !ok {
		return uiNativeDef(hwnd, msg, wParam, lParam)
	}
	st := v.(*uiNativeControl)
	switch msg {
	case win.WM_NCDESTROY:
		res := uiNativeDef(hwnd, msg, wParam, lParam)
		uiNativeControls.Delete(hwnd)
		return res
	case win.WM_ERASEBKGND:
		return 1
	case win.WM_PAINT:
		if st.combo && win.SendMessage(hwnd, win.CB_GETDROPPEDSTATE, 0, 0) != 0 {
			break
		}
		var ps win.PAINTSTRUCT
		hdc := win.BeginPaint(hwnd, &ps)
		if hdc != 0 {
			uiPaintNativeControl(hwnd, hdc, st)
			win.EndPaint(hwnd, &ps)
		}
		return 0
	case win.WM_PRINTCLIENT:
		hdc := win.HDC(wParam)
		if hdc != 0 {
			uiPaintNativeControl(hwnd, hdc, st)
		}
		return 0
	case win.WM_MOUSEMOVE:
		if !st.hover {
			st.hover = true
			uiNativeInvalidate(hwnd)
		}
		tme := win.TRACKMOUSEEVENT{CbSize: uint32(unsafe.Sizeof(win.TRACKMOUSEEVENT{})), DwFlags: win.TME_LEAVE, HwndTrack: hwnd}
		win.TrackMouseEvent(&tme)
		return uiNativeDef(hwnd, msg, wParam, lParam)
	case win.WM_MOUSELEAVE:
		st.hover = false
		st.pressed = false
		uiNativeInvalidate(hwnd)
		return 0
	case win.WM_LBUTTONDOWN:
		st.pressed = true
		uiNativeInvalidate(hwnd)
		res := uiNativeDef(hwnd, msg, wParam, lParam)
		st.pressed = false
		uiNativeInvalidate(hwnd)
		return res
	case win.WM_LBUTTONUP:
		st.pressed = false
		uiNativeInvalidate(hwnd)
		return uiNativeDef(hwnd, msg, wParam, lParam)
	case win.WM_CAPTURECHANGED:
		st.pressed = false
		uiNativeInvalidate(hwnd)
		return uiNativeDef(hwnd, msg, wParam, lParam)
	case win.WM_SETFOCUS, win.WM_KILLFOCUS, win.WM_ENABLE, win.WM_SETTEXT, win.WM_SIZE, win.WM_FONTCHANGE:
		res := uiNativeDef(hwnd, msg, wParam, lParam)
		st.pressed = false
		uiNativeInvalidate(hwnd)
		return res
	case win.CB_SETCURSEL:
		res := uiNativeDef(hwnd, msg, wParam, lParam)
		uiNativeInvalidate(hwnd)
		return res
	}
	return uiNativeDef(hwnd, msg, wParam, lParam)
}

func uiNativeText(hwnd win.HWND) string {
	n, _, _ := uiProcGetWindowTextLength.Call(uintptr(hwnd))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	uiProcGetWindowText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}

func uiNativeComboText(hwnd win.HWND) string {
	idx := win.SendMessage(hwnd, win.CB_GETCURSEL, 0, 0)
	if idx == win.CB_ERR {
		return ""
	}
	ln := win.SendMessage(hwnd, win.CB_GETLBTEXTLEN, idx, 0)
	if ln == win.CB_ERR || ln <= 0 || ln > 2048 {
		return ""
	}
	buf := make([]uint16, ln+1)
	win.SendMessage(hwnd, win.CB_GETLBTEXT, idx, uintptr(unsafe.Pointer(&buf[0])))
	return syscall.UTF16ToString(buf)
}

func uiGDIBrush(color uint32) uintptr {
	b, _, _ := uiProcCreateSolidBrush.Call(uintptr(color))
	return b
}

func uiGDIPen(color uint32) uintptr {
	p, _, _ := uiProcCreatePen.Call(uintptr(win.PS_SOLID), 1, uintptr(color))
	return p
}

func uiNativeRoundRect(hdc win.HDC, left, top, right, bottom, radius int, brush, pen uintptr) {
	oldBrush := win.SelectObject(hdc, win.HGDIOBJ(brush))
	var oldPen win.HGDIOBJ
	if pen != 0 {
		oldPen = win.SelectObject(hdc, win.HGDIOBJ(pen))
	} else {
		oldPen = win.SelectObject(hdc, win.GetStockObject(win.NULL_PEN))
	}
	win.RoundRect(hdc, int32(left), int32(top), int32(right), int32(bottom), int32(radius*2), int32(radius*2))
	win.SelectObject(hdc, oldPen)
	win.SelectObject(hdc, oldBrush)
}

func uiNativeFillRect(hdc win.HDC, left, top, right, bottom int, color uint32) {
	br := uiGDIBrush(color)
	old := win.SelectObject(hdc, win.HGDIOBJ(br))
	uiProcPatBlt.Call(uintptr(hdc), uintptr(left), uintptr(top), uintptr(right-left), uintptr(bottom-top), uintptr(win.PATCOPY))
	win.SelectObject(hdc, old)
	win.DeleteObject(win.HGDIOBJ(br))
}

func uiGDIDrawText(hdc win.HDC, text string, rect win.RECT, color uint32, align uint32) {
	p, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	win.SetBkMode(hdc, win.TRANSPARENT)
	win.SetTextColor(hdc, win.COLORREF(color))
	win.DrawTextEx(hdc, p, -1, &rect, align|win.DT_SINGLELINE|win.DT_VCENTER|win.DT_END_ELLIPSIS|win.DT_NOPREFIX, nil)
}

func uiPaintNativeControl(hwnd win.HWND, target win.HDC, st *uiNativeControl) {
	var rc win.RECT
	if !win.GetClientRect(hwnd, &rc) || rc.Right <= 0 || rc.Bottom <= 0 {
		return
	}
	w, h := int(rc.Right), int(rc.Bottom)
	mem := win.CreateCompatibleDC(target)
	if mem == 0 {
		return
	}
	defer win.DeleteDC(mem)
	bmp := win.CreateCompatibleBitmap(target, rc.Right, rc.Bottom)
	if bmp == 0 {
		return
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	oldBmp := win.SelectObject(mem, win.HGDIOBJ(bmp))
	defer win.SelectObject(mem, oldBmp)

	fontHandle := win.SendMessage(hwnd, win.WM_GETFONT, 0, 0)
	var oldFont win.HGDIOBJ
	if fontHandle != 0 {
		oldFont = win.SelectObject(mem, win.HGDIOBJ(fontHandle))
		defer win.SelectObject(mem, oldFont)
	}

	if st.button {
		uiPaintThemedButton(hwnd, mem, w, h, st)
	} else if st.combo {
		uiPaintThemedCombo(hwnd, mem, w, h, st)
	}
	win.BitBlt(target, 0, 0, rc.Right, rc.Bottom, mem, 0, 0, win.SRCCOPY)
}

func uiPaintThemedButton(hwnd win.HWND, hdc win.HDC, w, h int, st *uiNativeControl) {
	_ = hwnd
	disabled := !win.IsWindowEnabled(hwnd)
	focused := win.GetFocus() == hwnd
	hover := st.hover && !disabled
	pressed := st.pressed && hover
	bg, border, fg := uint32(uiColSurface), uint32(uiColBorderStrong), uint32(uiColSecondary)
	drawFill, drawBorder := true, true
	switch st.kind {
	case uiButtonInk:
		bg, border, fg = uint32(uiColInk), uint32(uiColInk), uint32(uiColBg)
		if hover {
			bg, border = uint32(uiColInkHover), uint32(uiColInkHover)
		}
		if pressed {
			bg, border = uint32(uiColInkPressed), uint32(uiColInkPressed)
		}
		if disabled {
			bg, border, fg = uint32(uiColSurface2), uint32(uiColBorder), uint32(uiColMuted)
		}
	case uiButtonDanger:
		fg, border = uint32(uiColDanger), uint32(uiColDanger)
		if hover {
			bg, border = uint32(uiColDangerSoft), uint32(uiColDanger)
		}
		if pressed {
			bg = uint32(uiColDangerSoft)
		}
		if disabled {
			bg, border, fg = uint32(uiColSurface2), uint32(uiColBorder), uint32(uiColMuted)
		}
	case uiButtonGhost:
		drawBorder = false
		drawFill = hover || pressed
		bg, fg = uint32(uiColSurface2), uint32(uiColSecondary)
		if hover {
			bg, fg = uint32(uiColAccentSoft), uint32(uiColAccentText)
		}
		if disabled {
			drawFill = false
			fg = uint32(uiColMuted)
		}
	default: // outline
		if hover {
			bg, border, fg = uint32(uiColSurfaceHover), uint32(uiColBorderStrong), uint32(uiColAccentText)
		}
		if pressed {
			bg, fg = uint32(uiColAccentSoft), uint32(uiColAccentText)
		}
		if disabled {
			bg, border, fg = uint32(uiColSurface2), uint32(uiColBorder), uint32(uiColMuted)
		}
	}
	radius := h / 9
	if radius < 3 {
		radius = 3
	}
	if radius > 5 {
		radius = 5
	}
	if st.kind == uiButtonGhost {
		// 透明文字按钮仅用于纸面背景；悬停时再画一块浅色圆角底。
		uiNativeFillRect(hdc, 0, 0, w, h, uint32(uiColBg))
		if drawFill {
			br := uiGDIBrush(bg)
			uiNativeRoundRect(hdc, 0, 0, w, h, radius, br, 0)
			win.DeleteObject(win.HGDIOBJ(br))
		}
	} else if drawFill {
		// 先铺满控件底色，圆角外才不会露出内存位图的黑色初始像素。
		uiNativeFillRect(hdc, 0, 0, w, h, bg)
		br := uiGDIBrush(bg)
		uiNativeRoundRect(hdc, 0, 0, w, h, radius, br, 0)
		win.DeleteObject(win.HGDIOBJ(br))
	}
	if drawBorder {
		pen := uiGDIPen(border)
		nullBrush := win.GetStockObject(win.NULL_BRUSH)
		uiNativeRoundRect(hdc, 0, 0, w, h, radius, uintptr(nullBrush), pen)
		win.DeleteObject(win.HGDIOBJ(pen))
	}
	if focused && !disabled {
		pen := uiGDIPen(uint32(uiColAccent))
		nullBrush := win.GetStockObject(win.NULL_BRUSH)
		inset := 1
		uiNativeRoundRect(hdc, inset, inset, w-inset, h-inset, radius, uintptr(nullBrush), pen)
		win.DeleteObject(win.HGDIOBJ(pen))
	}
	pad := 10
	if w < 80 {
		pad = 6
	}
	tr := win.RECT{Left: int32(pad), Top: 0, Right: int32(w - pad), Bottom: int32(h)}
	uiGDIDrawText(hdc, uiNativeText(hwnd), tr, fg, win.DT_CENTER)
}

func uiPaintThemedCombo(hwnd win.HWND, hdc win.HDC, w, h int, st *uiNativeControl) {
	disabled := !win.IsWindowEnabled(hwnd)
	bg, border, fg := uint32(uiColSurface), uint32(uiColBorderStrong), uint32(uiColText)
	if st.hover && !disabled {
		border = uint32(uiColAccent)
	}
	if disabled {
		bg, fg = uint32(uiColSurface2), uint32(uiColMuted)
	}
	radius := 4
	uiNativeFillRect(hdc, 0, 0, w, h, bg)
	br := uiGDIBrush(bg)
	uiNativeRoundRect(hdc, 0, 0, w, h, radius, br, 0)
	win.DeleteObject(win.HGDIOBJ(br))
	br2 := uiGDIBrush(border)
	uiNativeRoundRect(hdc, 1, 1, w-1, h-1, radius, br2, 0)
	win.DeleteObject(win.HGDIOBJ(br2))
	tr := win.RECT{Left: 10, Top: 0, Right: int32(w - 26), Bottom: int32(h)}
	uiGDIDrawText(hdc, uiNativeComboText(hwnd), tr, fg, win.DT_LEFT)
	arrow := uint32(uiColSecondary)
	if disabled {
		arrow = uint32(uiColMuted)
	}
	// 两支短斜线组成的下拉标记，避免依赖字体里是否包含特殊箭头。
	ax := w - 17
	ay := h / 2
	pen := uiGDIPen(arrow)
	oldPen := win.SelectObject(hdc, win.HGDIOBJ(pen))
	win.MoveToEx(hdc, ax-4, ay-2, nil)
	win.LineTo(hdc, int32(ax), int32(ay+2))
	win.LineTo(hdc, int32(ax+4), int32(ay-2))
	win.SelectObject(hdc, oldPen)
	win.DeleteObject(win.HGDIOBJ(pen))
}

const uiSPIGetWorkArea = 0x0030

func uiWorkAreaPixels() (win.RECT, bool) {
	var rc win.RECT
	if !win.SystemParametersInfo(uiSPIGetWorkArea, 0, unsafe.Pointer(&rc), 0) {
		return rc, false
	}
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return rc, false
	}
	return rc, true
}

// uiFitWindowToWorkArea 把记住的窗口尺寸限制在当前显示器的工作区内。
// 窗口尺寸由 walk 以 96DPI 为单位保存，因此用屏幕 DPI 把工作区换算回同一口径。
func uiFitWindowToWorkArea(w, h, minW, minH int) (int, int) {
	area, ok := uiWorkAreaPixels()
	if !ok {
		return w, h
	}
	dpi := 96
	if screen := win.GetDC(0); screen != 0 {
		if v := win.GetDeviceCaps(screen, win.LOGPIXELSX); v > 0 {
			dpi = int(v)
		}
		win.ReleaseDC(0, screen)
	}
	maxW := int(float64(area.Right-area.Left)*96.0/float64(dpi)) - 32
	maxH := int(float64(area.Bottom-area.Top)*96.0/float64(dpi)) - 48
	if maxW < minW {
		maxW = minW
	}
	if maxH < minH {
		maxH = minH
	}
	if w > maxW {
		w = maxW
	}
	if h > maxH {
		h = maxH
	}
	return w, h
}

// uiCenterWindowOnWorkArea 修正 Windows 在窗口尺寸超过屏幕时给出的偏移位置，
// 确保主窗口完整落在工作区内。
func uiCenterWindowOnWorkArea(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	area, ok := uiWorkAreaPixels()
	if !ok {
		return
	}
	var wr win.RECT
	if !win.GetWindowRect(hwnd, &wr) {
		return
	}
	w, h := int(wr.Right-wr.Left), int(wr.Bottom-wr.Top)
	x := int(area.Left) + (int(area.Right-area.Left)-w)/2
	y := int(area.Top) + (int(area.Bottom-area.Top)-h)/2
	if x < int(area.Left) {
		x = int(area.Left)
	}
	if y < int(area.Top) {
		y = int(area.Top)
	}
	win.SetWindowPos(hwnd, 0, int32(x), int32(y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
}
