//go:build windows

package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	closeActionMinimize = "minimize"
	closeActionQuit     = "quit"

	tdCloseMinimize = 111
	tdCloseQuit     = 112
)

type closeConfig struct {
	Action string `json:"action,omitempty"`
}

func closeConfigPath(keyPath string) string {
	return filepath.Join(filepath.Dir(keyPath), "close.json")
}

func normalizeCloseAction(action string) string {
	switch strings.TrimSpace(action) {
	case closeActionMinimize:
		return closeActionMinimize
	case closeActionQuit:
		return closeActionQuit
	default:
		return ""
	}
}

func loadCloseConfig(keyPath string) closeConfig {
	var cfg closeConfig
	raw, err := os.ReadFile(closeConfigPath(keyPath))
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(raw, &cfg)
	cfg.Action = normalizeCloseAction(cfg.Action)
	return cfg
}

func saveCloseConfig(keyPath string, cfg closeConfig) error {
	cfg.Action = normalizeCloseAction(cfg.Action)
	path := closeConfigPath(keyPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	return os.WriteFile(path, payload, 0o600)
}

// promptCloseAction 弹出关闭方式选择框，支持勾选记住选择；取消返回空动作。
func promptCloseAction(hwnd uintptr) (action string, remember bool) {
	titlePtr, err := syscall.UTF16PtrFromString(appTitle)
	if err != nil {
		return "", false
	}
	instrPtr, err := syscall.UTF16PtrFromString("要如何处理关闭窗口？")
	if err != nil {
		return "", false
	}
	contentPtr, err := syscall.UTF16PtrFromString(
		"选择「最小化到任务栏」将窗口最小化并保留在任务栏；选择「关闭程序」将退出" + appTitle + "。",
	)
	if err != nil {
		return "", false
	}
	btnMinPtr, err := syscall.UTF16PtrFromString("最小化到任务栏")
	if err != nil {
		return "", false
	}
	btnQuitPtr, err := syscall.UTF16PtrFromString("关闭程序")
	if err != nil {
		return "", false
	}
	verifyPtr, err := syscall.UTF16PtrFromString("记住我的选择，下次不再询问")
	if err != nil {
		return "", false
	}

	parent := hwnd
	if parent != 0 {
		if r, _, _ := procShortcutWindowVisib.Call(parent); r == 0 {
			parent = 0
		}
	}

	icon, _ := loadIconFromICO(logoICO, 48)
	if icon != 0 {
		defer procDestroyIcon.Call(icon)
	}

	btnSpecs := []struct {
		id   int32
		text uintptr
	}{
		{tdCloseMinimize, uintptr(unsafe.Pointer(btnMinPtr))},
		{tdCloseQuit, uintptr(unsafe.Pointer(btnQuitPtr))},
	}
	btnBuf := make([]byte, len(btnSpecs)*taskDialogButtonSize)
	for i, b := range btnSpecs {
		off := i * taskDialogButtonSize
		binary.LittleEndian.PutUint32(btnBuf[off:off+4], uint32(b.id))
		binary.LittleEndian.PutUint64(btnBuf[off+4:off+12], uint64(b.text))
	}

	flags := uint32(tdfAllowDialogCancellation)
	if icon != 0 {
		flags |= tdfUseHIconMain
	}
	cfg := make([]byte, taskDialogConfigSize)
	putU32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(cfg[off:off+4], v) }
	putU64 := func(off int, v uintptr) { binary.LittleEndian.PutUint64(cfg[off:off+8], uint64(v)) }
	putU32(0, taskDialogConfigSize)
	putU64(4, parent)
	putU32(20, flags)
	putU64(28, uintptr(unsafe.Pointer(titlePtr)))
	putU64(36, icon)
	putU64(44, uintptr(unsafe.Pointer(instrPtr)))
	putU64(52, uintptr(unsafe.Pointer(contentPtr)))
	putU32(60, uint32(len(btnSpecs)))
	putU64(64, uintptr(unsafe.Pointer(&btnBuf[0])))
	putU32(72, uint32(tdCloseMinimize))
	putU64(92, uintptr(unsafe.Pointer(verifyPtr)))

	var clicked, verified int32
	r1, _, _ := procTaskDialogIndirect.Call(
		uintptr(unsafe.Pointer(&cfg[0])),
		uintptr(unsafe.Pointer(&clicked)),
		0,
		uintptr(unsafe.Pointer(&verified)),
	)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(instrPtr)
	runtime.KeepAlive(contentPtr)
	runtime.KeepAlive(btnMinPtr)
	runtime.KeepAlive(btnQuitPtr)
	runtime.KeepAlive(verifyPtr)
	runtime.KeepAlive(btnBuf)
	runtime.KeepAlive(cfg)

	if r1 != 0 {
		return fallbackClosePrompt()
	}
	switch clicked {
	case tdCloseMinimize:
		return closeActionMinimize, verified != 0
	case tdCloseQuit:
		return closeActionQuit, verified != 0
	default:
		return "", false
	}
}

func fallbackClosePrompt() (string, bool) {
	textPtr, err := syscall.UTF16PtrFromString(
		"要如何处理关闭窗口？\n\n是：最小化到任务栏\n否：关闭程序\n取消：保持窗口打开",
	)
	if err != nil {
		return "", false
	}
	titlePtr, err := syscall.UTF16PtrFromString(appTitle)
	if err != nil {
		return "", false
	}
	r, _, _ := procUser32MessageBoxW.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)),
		mbYesNo|mbCancel|mbIconQuestion|mbSetForeground|mbTopmost)
	runtime.KeepAlive(textPtr)
	runtime.KeepAlive(titlePtr)
	switch r {
	case 6: // IDYES
		return closeActionMinimize, false
	case 7: // IDNO
		return closeActionQuit, false
	default:
		return "", false
	}
}

func minimizeWindowToTaskbar(hwnd uintptr) {
	if hwnd != 0 {
		procShowWindow.Call(hwnd, swMinimize)
	}
}
