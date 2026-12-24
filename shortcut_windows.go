//go:build windows

package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	shortcutChoiceConfirm = 1
	shortcutChoiceCancel  = 2
	shortcutChoiceNever   = 3

	// TaskDialog 自定义按钮 ID 使用 100+，避免与 IDOK/IDCANCEL 等系统保留 ID 冲突。
	tdButtonConfirm = 101
	tdButtonCancel  = 102
	tdButtonNever   = 103

	tdfUseHIconMain            = 0x0002
	tdfAllowDialogCancellation = 0x0008

	csidlDesktopDirectory = 0x0010
)

var (
	modShortcutUser32  = syscall.NewLazyDLL("user32.dll")
	modShortcutShell32 = syscall.NewLazyDLL("shell32.dll")
	modShortcutComctl  = syscall.NewLazyDLL("comctl32.dll")

	procTaskDialogIndirect  = modShortcutComctl.NewProc("TaskDialogIndirect")
	procSHGetFolderPathW    = modShortcutShell32.NewProc("SHGetFolderPathW")
	procShortcutWindowVisib = modShortcutUser32.NewProc("IsWindowVisible")
)

// commctrl.h 用 pshpack1 定义了 TASKDIALOGCONFIG / TASKDIALOG_BUTTON（无对齐填充）：
// x64 下 sizeof(TASKDIALOGCONFIG)=160、sizeof(TASKDIALOG_BUTTON)=12。
// Go 结构体会自动插入对齐填充，因此这里按 C 的精确偏移手工写入字节缓冲。
const (
	taskDialogConfigSize = 160
	taskDialogButtonSize = 12
)

type shortcutConfig struct {
	DontAsk bool `json:"dont_ask"`
}

func shortcutConfigPath(keyPath string) string {
	return filepath.Join(filepath.Dir(keyPath), "shortcut.json")
}

func loadShortcutConfig(keyPath string) shortcutConfig {
	var cfg shortcutConfig
	raw, err := os.ReadFile(shortcutConfigPath(keyPath))
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(raw, &cfg)
	return cfg
}

func saveShortcutConfig(keyPath string, cfg shortcutConfig) error {
	path := shortcutConfigPath(keyPath)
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

func desktopDir() (string, error) {
	var buf [1024]uint16
	r, _, _ := procSHGetFolderPathW.Call(0, csidlDesktopDirectory, 0, 0, uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return "", errors.New("无法获取桌面目录")
	}
	dir := syscall.UTF16ToString(buf[:])
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("无法获取桌面目录")
	}
	return dir, nil
}

func desktopShortcutPath() (string, error) {
	dir, err := desktopDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, appTitle+".lnk"), nil
}

// promptDesktopShortcut 弹出三选项原生对话框：是 / 否 / 不再提示。
func promptDesktopShortcut(hwnd uintptr) int {
	titlePtr, err := syscall.UTF16PtrFromString(appTitle)
	if err != nil {
		return shortcutChoiceCancel
	}
	instrPtr, err := syscall.UTF16PtrFromString("是否保留快捷方式到桌面？")
	if err != nil {
		return shortcutChoiceCancel
	}
	contentPtr, err := syscall.UTF16PtrFromString(
		"选择「是」将在桌面创建「狼的提问箱」快捷方式；选择「否」本次跳过，下次关闭仍会询问；选择「不再提示」以后不再弹出。",
	)
	if err != nil {
		return shortcutChoiceCancel
	}
	btnConfirmPtr, err := syscall.UTF16PtrFromString("是")
	if err != nil {
		return shortcutChoiceCancel
	}
	btnCancelPtr, err := syscall.UTF16PtrFromString("否")
	if err != nil {
		return shortcutChoiceCancel
	}
	btnNeverPtr, err := syscall.UTF16PtrFromString("不再提示")
	if err != nil {
		return shortcutChoiceCancel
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

	// 三个自定义按钮（打包布局：int32 ID + 8 字节 PCWSTR）
	btnSpecs := []struct {
		id   int32
		text uintptr
	}{
		{tdButtonConfirm, uintptr(unsafe.Pointer(btnConfirmPtr))},
		{tdButtonCancel, uintptr(unsafe.Pointer(btnCancelPtr))},
		{tdButtonNever, uintptr(unsafe.Pointer(btnNeverPtr))},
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
	putU32(0, taskDialogConfigSize) // cbSize
	putU64(4, parent)               // hwndParent
	putU32(20, flags)               // dwFlags
	putU64(28, uintptr(unsafe.Pointer(titlePtr)))
	putU64(36, icon) // hMainIcon（TDF_USE_HICON_MAIN）
	putU64(44, uintptr(unsafe.Pointer(instrPtr)))
	putU64(52, uintptr(unsafe.Pointer(contentPtr)))
	putU32(60, uint32(len(btnSpecs)))
	putU64(64, uintptr(unsafe.Pointer(&btnBuf[0])))
	putU32(72, uint32(tdButtonConfirm)) // nDefaultButton

	var clicked int32
	r1, _, _ := procTaskDialogIndirect.Call(
		uintptr(unsafe.Pointer(&cfg[0])),
		uintptr(unsafe.Pointer(&clicked)),
		0,
		0,
	)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(instrPtr)
	runtime.KeepAlive(contentPtr)
	runtime.KeepAlive(btnConfirmPtr)
	runtime.KeepAlive(btnCancelPtr)
	runtime.KeepAlive(btnNeverPtr)
	runtime.KeepAlive(btnBuf)
	runtime.KeepAlive(cfg)

	if r1 != 0 {
		return fallbackShortcutPrompt()
	}
	switch clicked {
	case tdButtonConfirm:
		return shortcutChoiceConfirm
	case tdButtonNever:
		return shortcutChoiceNever
	default:
		return shortcutChoiceCancel
	}
}

// fallbackShortcutPrompt 在 TaskDialog 不可用时退回系统 MessageBox（三按钮映射）。
func fallbackShortcutPrompt() int {
	textPtr, err := syscall.UTF16PtrFromString(
		"是否保留快捷方式到桌面？\n\n是：在桌面创建「狼的提问箱」快捷方式\n否：本次跳过（下次仍会询问）\n取消：不再提示",
	)
	if err != nil {
		return shortcutChoiceCancel
	}
	titlePtr, err := syscall.UTF16PtrFromString(appTitle)
	if err != nil {
		return shortcutChoiceCancel
	}
	// MB_YESNOCANCEL | MB_ICONINFORMATION
	r, _, _ := procUser32MessageBoxW.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x43)
	runtime.KeepAlive(textPtr)
	runtime.KeepAlive(titlePtr)
	switch r {
	case 6: // IDYES
		return shortcutChoiceConfirm
	case 2: // IDCANCEL
		return shortcutChoiceNever
	default: // IDNO
		return shortcutChoiceCancel
	}
}

func createDesktopShortcut(lnkPath string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法获取程序路径：%w", err)
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return fmt.Errorf("无法解析程序路径：%w", err)
	}
	script := `$ErrorActionPreference = 'Stop'
$ws = New-Object -ComObject WScript.Shell
$sc = $ws.CreateShortcut($env:TB_SHORTCUT_LINK)
$sc.TargetPath = $env:TB_SHORTCUT_TARGET
$sc.WorkingDirectory = Split-Path -Parent $env:TB_SHORTCUT_TARGET
$sc.IconLocation = $env:TB_SHORTCUT_TARGET + ',0'
$sc.Description = $env:TB_SHORTCUT_DESC
$sc.Save()`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = append(os.Environ(),
		"TB_SHORTCUT_LINK="+lnkPath,
		"TB_SHORTCUT_TARGET="+exePath,
		"TB_SHORTCUT_DESC="+appTitle,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v：%s", err, strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(lnkPath); err != nil {
		return errors.New("快捷方式未生成")
	}
	return nil
}

func desktopShortcutExists() bool {
	lnkPath, err := desktopShortcutPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(lnkPath)
	return err == nil
}

// addDesktopShortcut 在桌面创建指向当前程序的快捷方式，并同步本地状态，
// 使后续关闭窗口时不再弹出确认框。
func addDesktopShortcut(keyPath string) error {
	lnkPath, err := desktopShortcutPath()
	if err != nil {
		return err
	}
	if err := createDesktopShortcut(lnkPath); err != nil {
		return err
	}
	_ = saveShortcutConfig(keyPath, shortcutConfig{DontAsk: true})
	return nil
}

// maybeOfferDesktopShortcut 在关闭/退出客户端时询问是否保留桌面快捷方式。
// 已存在快捷方式或用户选择过「不再提示」时静默跳过。
func maybeOfferDesktopShortcut(keyPath string, hwnd uintptr) {
	if desktopShortcutExists() {
		return
	}
	if loadShortcutConfig(keyPath).DontAsk {
		return
	}
	switch promptDesktopShortcut(hwnd) {
	case shortcutChoiceConfirm:
		if err := addDesktopShortcut(keyPath); err != nil {
			showMessageBox(appTitle, "创建桌面快捷方式失败：\n"+err.Error())
		}
	case shortcutChoiceNever:
		_ = saveShortcutConfig(keyPath, shortcutConfig{DontAsk: true})
	}
}
