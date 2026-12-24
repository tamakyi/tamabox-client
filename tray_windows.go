//go:build windows

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// 托盘与系统通知使用原生 Win32 API（Shell_NotifyIconW + 窗口子类化），不引入额外的托盘依赖。
// 主窗口创建后接管 WndProc：
//   - 点击最小化按钮 → 由系统正常最小化到任务栏
//   - 点击关闭按钮 → 交给 onClose 处理（询问最小化到任务栏或关闭程序，可记住选择）
//   - 托盘左键单击 / 双击 → 恢复并前台显示主窗口
//   - 托盘右键 → 显示主窗口 / 隐藏到托盘 / 管理站点 / 添加站点 / 退出
//   - Shell_NotifyIconW(NIF_INFO) 用于托盘气泡系统通知

const (
	wmTrayCallback = 0x8001 // WM_APP + 1

	wmNull       = 0x0000
	wmClose      = 0x0010
	wmDestroy    = 0x0002
	wmSetIcon    = 0x0080
	wmSysCommand = 0x0112
	scMinimize   = 0xF020

	iconSmall = 0
	iconBig   = 1

	swHide     = 0
	swShow     = 5
	swMinimize = 6
	swRestore  = 9

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpShowWindow = 0x0040

	smCxIcon    = 11
	smCxSmIcon  = 49
	wmLButtonUp = 0x0202
	wmLButtonDb = 0x0203
	wmRButtonUp = 0x0205
	wmContextUp = 0x007B

	ninBalloonUserClick = 0x0405

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x0001
	nifIcon    = 0x0002
	nifTip     = 0x0004
	nifInfo    = 0x0010

	niifInfo = 0x0001

	mfString    = 0x0000
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	menuShow         = 1
	menuHide         = 2
	menuProfiles     = 3
	menuImport       = 4
	menuExit         = 5
	menuCheckUpdate  = 6
	menuNotifyOpen   = 7
	menuNotifyRead   = 8
	menuNotifySnooze = 9
	menuAddShortcut  = 10
)

var (
	modTrayUser32  = syscall.NewLazyDLL("user32.dll")
	modTrayShell32 = syscall.NewLazyDLL("shell32.dll")

	procShellNotifyIconW         = modTrayShell32.NewProc("Shell_NotifyIconW")
	procCreatePopupMenu          = modTrayUser32.NewProc("CreatePopupMenu")
	procAppendMenuW              = modTrayUser32.NewProc("AppendMenuW")
	procDestroyMenu              = modTrayUser32.NewProc("DestroyMenu")
	procTrackPopupMenuEx         = modTrayUser32.NewProc("TrackPopupMenuEx")
	procGetCursorPos             = modTrayUser32.NewProc("GetCursorPos")
	procShowWindow               = modTrayUser32.NewProc("ShowWindow")
	procSetForegroundWindow      = modTrayUser32.NewProc("SetForegroundWindow")
	procIsIconic                 = modTrayUser32.NewProc("IsIconic")
	procSetWindowLongPtrW        = modTrayUser32.NewProc("SetWindowLongPtrW")
	procSetWindowLongW           = modTrayUser32.NewProc("SetWindowLongW")
	procCallWindowProcW          = modTrayUser32.NewProc("CallWindowProcW")
	procDefWindowProcW           = modTrayUser32.NewProc("DefWindowProcW")
	procCreateIconFromResourceEx = modTrayUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = modTrayUser32.NewProc("DestroyIcon")
	procSendMessageW             = modTrayUser32.NewProc("SendMessageW")
	procFindWindowW              = modTrayUser32.NewProc("FindWindowW")
	procPostMessageW             = modTrayUser32.NewProc("PostMessageW")
	procGetSystemMetrics         = modTrayUser32.NewProc("GetSystemMetrics")
	procGetForegroundWindow      = modTrayUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessID = modTrayUser32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput        = modTrayUser32.NewProc("AttachThreadInput")
	procBringWindowToTop         = modTrayUser32.NewProc("BringWindowToTop")
	procSetWindowPos             = modTrayUser32.NewProc("SetWindowPos")
	procGetCurrentThreadId       = syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentThreadId")
)

// notifyIconData 对应 64 位 Windows 下的 NOTIFYICONDATAW（976 字节）。
type notifyIconData struct {
	cbSize           uint32
	_                uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	_                uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type trayPoint struct {
	x int32
	y int32
}

type trayController struct {
	mu             sync.Mutex
	hwnd           uintptr
	oldProc        uintptr
	data           notifyIconData
	icon           uintptr
	smallIcon      uintptr
	bigIcon        uintptr
	active         bool
	closed         bool
	allowClose     bool
	hideNotified   bool
	pendingNav     string
	localBase      string
	navigate       func(string)
	quit           func()
	onClose        func()
	onCheckUpdate  func()
	onNotifyOpen   func()
	onNotifyRead   func()
	onNotifySnooze func()
	onAddShortcut  func()
}

// SetShortcutAction 设置托盘菜单「添加快捷方式到桌面」的回调。
func (t *trayController) SetShortcutAction(add func()) {
	t.mu.Lock()
	t.onAddShortcut = add
	t.mu.Unlock()
}

// SetNotificationActions 交给系统托盘菜单的三个提问通知快捷操作。回调在
// 主窗口 UI 线程上执行（调用方负责转回 UI 线程）。
func (t *trayController) SetNotificationActions(open, markRead, snooze func()) {
	t.mu.Lock()
	t.onNotifyOpen = open
	t.onNotifyRead = markRead
	t.onNotifySnooze = snooze
	t.mu.Unlock()
}

var (
	activeTrayMu sync.RWMutex
	activeTray   *trayController

	mainWndProc = syscall.NewCallback(mainWindowProc)

	desktopTargetHandlerMu sync.RWMutex
	desktopTargetHandler   func(string) bool
)

// setDesktopTargetHandler 设置原生界面处理通知点击目标的回调；返回 true 表示已消费，不再交给浏览器。
func setDesktopTargetHandler(fn func(string) bool) {
	desktopTargetHandlerMu.Lock()
	desktopTargetHandler = fn
	desktopTargetHandlerMu.Unlock()
}

func currentDesktopTargetHandler() func(string) bool {
	desktopTargetHandlerMu.RLock()
	fn := desktopTargetHandler
	desktopTargetHandlerMu.RUnlock()
	return fn
}

func setActiveTray(t *trayController) {
	activeTrayMu.Lock()
	activeTray = t
	activeTrayMu.Unlock()
}

func clearActiveTray(t *trayController) {
	activeTrayMu.Lock()
	if activeTray == t {
		activeTray = nil
	}
	activeTrayMu.Unlock()
}

func currentTray() *trayController {
	activeTrayMu.RLock()
	t := activeTray
	activeTrayMu.RUnlock()
	return t
}

func copyUTF16(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	src := syscall.StringToUTF16(s)
	if len(src) > len(dst) {
		src = src[:len(dst)]
		src[len(src)-1] = 0
	}
	copy(dst, src)
}

func systemMetric(index uintptr, fallback int) int {
	r, _, _ := procGetSystemMetrics.Call(index)
	if int(r) <= 0 {
		return fallback
	}
	return int(r)
}

// loadIconFromICO 从内嵌 ICO 中挑选最接近尺寸的条目，创建 HICON。
func loadIconFromICO(data []byte, size int) (uintptr, error) {
	if len(data) < 6 {
		return 0, errors.New("图标数据无效")
	}
	if binary.LittleEndian.Uint16(data[0:2]) != 0 || binary.LittleEndian.Uint16(data[2:4]) != 1 {
		return 0, errors.New("不是有效的 ICO 文件")
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if count <= 0 || len(data) < 6+count*16 {
		return 0, errors.New("ICO 目录不完整")
	}
	bestOff, bestLen := uint32(0), uint32(0)
	bestDiff := int(^uint(0) >> 1)
	for i := 0; i < count; i++ {
		entry := data[6+i*16 : 6+(i+1)*16]
		w := int(entry[0])
		if w == 0 {
			w = 256
		}
		diff := w - size
		if diff < 0 {
			diff = -diff
		}
		off := binary.LittleEndian.Uint32(entry[12:16])
		n := binary.LittleEndian.Uint32(entry[8:12])
		if n == 0 || uint64(off)+uint64(n) > uint64(len(data)) {
			continue
		}
		if diff < bestDiff {
			bestDiff = diff
			bestOff = off
			bestLen = n
		}
	}
	if bestLen == 0 {
		return 0, errors.New("ICO 中没有可用的图像")
	}
	ptr := uintptr(unsafe.Pointer(&data[bestOff]))
	r1, _, callErr := procCreateIconFromResourceEx.Call(
		ptr,
		uintptr(bestLen),
		1, // fIcon
		0x00030000,
		uintptr(size),
		uintptr(size),
		0,
	)
	runtime.KeepAlive(data)
	if r1 == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx: %w", callErr)
	}
	return r1, nil
}

func setWindowLongPtr(hwnd uintptr, index uintptr, value uintptr) uintptr {
	proc := procSetWindowLongPtrW
	if proc.Find() != nil {
		proc = procSetWindowLongW
	}
	r, _, _ := proc.Call(hwnd, index, value)
	return r
}

// bringWindowToForeground 恢复并置前窗口；通过 AttachThreadInput 绕过 Windows 前台锁，
// 保证从托盘或后台 goroutine 弹出的窗口直接出现在最前面。
func bringWindowToForeground(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}
	curThread, _, _ := procGetCurrentThreadId.Call()
	fg, _, _ := procGetForegroundWindow.Call()
	var fgThread uintptr
	if fg != 0 {
		fgThread, _, _ = procGetWindowThreadProcessID.Call(fg, 0)
	}
	attached := false
	if fgThread != 0 && fgThread != curThread {
		if r, _, _ := procAttachThreadInput.Call(curThread, fgThread, 1); r != 0 {
			attached = true
		}
	}
	flags := uintptr(swpNoSize | swpNoMove | swpShowWindow)
	procSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, flags) // HWND_TOPMOST
	procSetWindowPos.Call(hwnd, ^uintptr(1), 0, 0, 0, 0, flags) // HWND_NOTOPMOST
	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)
	if attached {
		procAttachThreadInput.Call(curThread, fgThread, 0)
	}
}

func showWindowForeground(hwnd uintptr) {
	bringWindowToForeground(hwnd)
}

func appendMenuString(hmenu uintptr, flags uintptr, id uintptr, text string) {
	p, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	procAppendMenuW.Call(hmenu, flags, id, uintptr(unsafe.Pointer(p)))
}

// StartDesktopTray 创建托盘图标并接管主窗口 WndProc（关闭动作交给 onClose 处理）。
func StartDesktopTray(hwnd uintptr, localBase string, navigate func(string), quit func(), onClose func(), checkUpdate func()) (trayHandle, error) {
	if hwnd == 0 {
		return nil, errors.New("窗口句柄无效")
	}
	t := &trayController{
		hwnd:          hwnd,
		localBase:     localBase,
		navigate:      navigate,
		quit:          quit,
		onClose:       onClose,
		onCheckUpdate: checkUpdate,
	}

	smSmall := systemMetric(smCxSmIcon, 16)
	smBig := systemMetric(smCxIcon, 32)
	small, _ := loadIconFromICO(logoICO, smSmall)
	big, _ := loadIconFromICO(logoICO, smBig)
	t.smallIcon = small
	t.bigIcon = big
	t.icon = small
	if t.icon == 0 {
		t.icon = big
	}
	if small != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, small)
	}
	if big != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconBig, big)
	}

	t.data.cbSize = uint32(unsafe.Sizeof(t.data))
	t.data.hWnd = hwnd
	t.data.uID = 1
	t.data.uFlags = nifMessage | nifIcon | nifTip
	t.data.uCallbackMessage = wmTrayCallback
	t.data.hIcon = t.icon
	copyUTF16(t.data.szTip[:], appTitle)

	setActiveTray(t)
	old := setWindowLongPtr(hwnd, ^uintptr(3), mainWndProc)
	if old == 0 {
		clearActiveTray(t)
		t.destroyIcons()
		return nil, errors.New("无法接管主窗口消息循环")
	}
	t.oldProc = old

	r1, _, callErr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.data)))
	if r1 == 0 {
		setWindowLongPtr(hwnd, ^uintptr(3), old)
		clearActiveTray(t)
		t.destroyIcons()
		return nil, fmt.Errorf("添加托盘图标失败: %w", callErr)
	}
	t.active = true
	return t, nil
}

func (t *trayController) destroyIcons() {
	if t.smallIcon != 0 {
		procDestroyIcon.Call(t.smallIcon)
		t.smallIcon = 0
	}
	if t.bigIcon != 0 {
		procDestroyIcon.Call(t.bigIcon)
		t.bigIcon = 0
	}
}

func (t *trayController) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	wasActive := t.active
	t.active = false
	data := t.data
	t.mu.Unlock()

	if wasActive {
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&data)))
	}
	clearActiveTray(t)
	if t.hwnd != 0 {
		procSendMessageW.Call(t.hwnd, wmSetIcon, iconSmall, 0)
		procSendMessageW.Call(t.hwnd, wmSetIcon, iconBig, 0)
	}
	t.destroyIcons()
}

func (t *trayController) notify(title, message string) {
	t.notifyWithNavigate(title, message, "")
}

func (t *trayController) notifyWithNavigate(title, message, target string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.active {
		return
	}
	t.pendingNav = target
	data := t.data
	data.uFlags = nifInfo
	data.dwInfoFlags = niifInfo
	copyUTF16(data.szInfoTitle[:], title)
	copyUTF16(data.szInfo[:], message)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&data)))
}

// handleBalloonClick 点击系统通知气泡：恢复主窗口；通知带有目标地址时跳转站内或打开外部链接。
func (t *trayController) handleBalloonClick() {
	showWindowForeground(t.hwnd)
	t.mu.Lock()
	target := t.pendingNav
	t.pendingNav = ""
	t.mu.Unlock()
	if target == "" {
		return
	}
	if handler := currentDesktopTargetHandler(); handler != nil && handler(target) {
		return
	}
	if t.localBase != "" && strings.HasPrefix(target, t.localBase) {
		if t.navigate != nil {
			t.navigate(target)
		}
		return
	}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		_ = openExternalURL(target)
		return
	}
	if t.navigate != nil {
		t.navigate(target)
	}
}

// RequestCloseWindow 放行一次真正的主窗口关闭（退出/切换站点时使用），
// 否则关闭消息会被托盘逻辑拦截成“隐藏到托盘”。
func (t *trayController) RequestCloseWindow() {
	t.mu.Lock()
	t.allowClose = true
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func (t *trayController) hideToTray() {
	procShowWindow.Call(t.hwnd, swHide)
	t.mu.Lock()
	needNotify := !t.hideNotified
	t.hideNotified = true
	t.mu.Unlock()
	if needNotify {
		t.notify(appTitle, "狼的提问箱已最小化到托盘，点击托盘图标可恢复窗口。")
	}
}

func (t *trayController) showMenu() {
	hmenu, _, _ := procCreatePopupMenu.Call()
	if hmenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hmenu)

	appendMenuString(hmenu, mfString, menuShow, "显示主窗口")
	appendMenuString(hmenu, mfString, menuHide, "隐藏到托盘")
	procAppendMenuW.Call(hmenu, mfSeparator, 0, 0)
	appendMenuString(hmenu, mfString, menuProfiles, "管理站点 / 切换站点")
	appendMenuString(hmenu, mfString, menuImport, "添加站点")
	appendMenuString(hmenu, mfString, menuAddShortcut, "添加快捷方式到桌面")
	procAppendMenuW.Call(hmenu, mfSeparator, 0, 0)
	appendMenuString(hmenu, mfString, menuCheckUpdate, "检查更新")
	t.mu.Lock()
	onNotifyOpen, onNotifyRead, onNotifySnooze, onAddShortcut := t.onNotifyOpen, t.onNotifyRead, t.onNotifySnooze, t.onAddShortcut
	t.mu.Unlock()
	if onNotifyOpen != nil || onNotifyRead != nil || onNotifySnooze != nil {
		procAppendMenuW.Call(hmenu, mfSeparator, 0, 0)
		if onNotifyOpen != nil {
			appendMenuString(hmenu, mfString, menuNotifyOpen, "打开最新通知")
		}
		if onNotifyRead != nil {
			appendMenuString(hmenu, mfString, menuNotifyRead, "标记最新提问已读")
		}
		if onNotifySnooze != nil {
			appendMenuString(hmenu, mfString, menuNotifySnooze, "10 分钟后再提醒")
		}
	}
	procAppendMenuW.Call(hmenu, mfSeparator, 0, 0)
	appendMenuString(hmenu, mfString, menuExit, "退出")

	var pt trayPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenuEx.Call(
		hmenu,
		tpmRightButton|tpmReturnCmd,
		uintptr(pt.x),
		uintptr(pt.y),
		t.hwnd,
		0,
	)
	procPostMessageW.Call(t.hwnd, wmNull, 0, 0)

	switch int(cmd) {
	case menuShow:
		showWindowForeground(t.hwnd)
	case menuHide:
		t.hideToTray()
	case menuProfiles:
		showWindowForeground(t.hwnd)
		if t.navigate != nil {
			t.navigate(t.localBase + "profiles")
		}
	case menuImport:
		showWindowForeground(t.hwnd)
		if t.navigate != nil {
			t.navigate(t.localBase + "import")
		}
	case menuAddShortcut:
		if onAddShortcut != nil {
			onAddShortcut()
		}
	case menuCheckUpdate:
		if t.onCheckUpdate != nil {
			t.onCheckUpdate()
		}
	case menuNotifyOpen:
		if onNotifyOpen != nil {
			onNotifyOpen()
		}
	case menuNotifyRead:
		if onNotifyRead != nil {
			onNotifyRead()
		}
	case menuNotifySnooze:
		if onNotifySnooze != nil {
			onNotifySnooze()
		}
	case menuExit:
		if t.quit != nil {
			t.quit()
		}
	}
}

func mainWindowProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	t := currentTray()
	if t != nil && t.hwnd == hwnd {
		switch msg {
		case wmTrayCallback:
			switch uint32(lParam & 0xFFFF) {
			case wmLButtonUp, wmLButtonDb:
				showWindowForeground(hwnd)
			case ninBalloonUserClick:
				t.handleBalloonClick()
			case wmRButtonUp, wmContextUp:
				t.showMenu()
			}
			return 0
		case wmClose:
			t.mu.Lock()
			allow := t.allowClose
			t.mu.Unlock()
			if !allow {
				if t.onClose != nil {
					t.onClose()
				}
				return 0
			}
			// 允许关闭：继续交给 walk 的窗口过程完成 Dispose/销毁。
		case wmDestroy:
			t.Close()
		}
		if t.oldProc != 0 {
			r, _, _ := procCallWindowProcW.Call(t.oldProc, hwnd, msg, wParam, lParam)
			return r
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func notifyDesktop(title, message string) {
	if t := currentTray(); t != nil {
		t.notify(title, message)
	}
}

func notifyDesktopWithClick(title, message, target string) bool {
	if t := currentTray(); t != nil {
		t.notifyWithNavigate(title, message, target)
		return true
	}
	return false
}

// showExistingInstanceWindow 唤醒已运行实例（可能已隐藏到托盘或停在登录页），找到则返回 true。
func showExistingInstanceWindow() bool {
	if cls, err := syscall.UTF16PtrFromString(`\o/ Walk_MainWindow_Class \o/`); err == nil {
		if hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0); hwnd != 0 {
			showWindowForeground(hwnd)
			return true
		}
	}
	title, err := syscall.UTF16PtrFromString(appTitle)
	if err != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
	if hwnd == 0 {
		return false
	}
	showWindowForeground(hwnd)
	return true
}
