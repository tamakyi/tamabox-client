package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"os/user"
	"syscall"
	"unsafe"
)

// 本地密钥文件在 Windows 上使用 DPAPI 加密后再落盘：密文与当前 Windows 用户绑定，
// 复制到其他机器或其他账号下无法解密。文件头用于识别加密格式，旧版明文文件仍可读取并会被迁移。
const secretMagic = "TBDPAPI1\n"

type dataBlob struct {
	cbData uint32
	pbData *byte
}

var (
	modCrypt32                = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtectData      = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData    = modCrypt32.NewProc("CryptUnprotectData")
	procKernel32LocalFree     = syscall.NewLazyDLL("kernel32.dll").NewProc("LocalFree")
	procShell32ShellExecuteW  = syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
	procUser32MessageBoxW     = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
	procUser32IsWindowVisible = syscall.NewLazyDLL("user32.dll").NewProc("IsWindowVisible")
	procKernel32CreateMutex   = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateMutexW")
	procKernel32CloseHandle   = syscall.NewLazyDLL("kernel32.dll").NewProc("CloseHandle")
)

const (
	mbOK              = 0x00000000
	mbCancel          = 0x00000002
	mbYesNo           = 0x00000004
	mbIconQuestion    = 0x00000020
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000
	mbTopmost         = 0x00040000
)

const cryptProtectUIForbidden = 0x1

func blobFromBytes(b []byte) dataBlob {
	if len(b) == 0 {
		return dataBlob{}
	}
	return dataBlob{cbData: uint32(len(b)), pbData: &b[0]}
}

func bytesFromBlob(b dataBlob) []byte {
	if b.cbData == 0 || b.pbData == nil {
		return nil
	}
	out := make([]byte, b.cbData)
	copy(out, unsafe.Slice(b.pbData, b.cbData))
	return out
}

func protectData(plain []byte) ([]byte, error) {
	in := blobFromBytes(plain)
	var out dataBlob
	r1, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer procKernel32LocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return bytesFromBlob(out), nil
}

func unprotectData(cipher []byte) ([]byte, error) {
	in := blobFromBytes(cipher)
	var out dataBlob
	r1, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	defer procKernel32LocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return bytesFromBlob(out), nil
}

// encodeSecret 把明文 JSON 加密为落盘格式（Windows 下加 DPAPI 头）。
func encodeSecret(plain []byte) ([]byte, error) {
	cipher, err := protectData(plain)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(secretMagic)+len(cipher))
	out = append(out, secretMagic...)
	out = append(out, cipher...)
	return out, nil
}

// decodeSecret 解密落盘格式；没有加密头的旧版明文 JSON 原样返回，实现平滑升级。
func decodeSecret(raw []byte) ([]byte, error) {
	if len(raw) >= len(secretMagic) && string(raw[:len(secretMagic)]) == secretMagic {
		return unprotectData(raw[len(secretMagic):])
	}
	return raw, nil
}

// secretIsSealed 判断落盘内容是否已是 DPAPI 加密格式；false 表示旧版明文。
func secretIsSealed(raw []byte) bool { return bytes.HasPrefix(raw, []byte(secretMagic)) }

// restrictFileACL 收紧密钥文件权限：移除继承权限，只保留当前用户完全控制。
// 失败时静默跳过（例如受限环境没有 icacls），不影响加密写入本身。
func restrictFileACL(path string) {
	u, err := user.Current()
	if err != nil || u.Username == "" {
		return
	}
	cmd := exec.Command("icacls", path, "/inheritance:r", "/grant:r", u.Username+":(F)")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
}

// openExternalURL 用系统默认浏览器/邮件客户端打开链接。
func openExternalURL(raw string) error {
	u, err := validateExternalURL(raw)
	if err != nil {
		return err
	}
	op, _ := syscall.UTF16PtrFromString("open")
	target, err := syscall.UTF16PtrFromString(u)
	if err != nil {
		return err
	}
	r1, _, _ := procShell32ShellExecuteW.Call(0,
		uintptr(unsafe.Pointer(op)),
		uintptr(unsafe.Pointer(target)),
		0, 0, 1)
	if r1 <= 32 {
		return fmt.Errorf("ShellExecuteW failed: %d", r1)
	}
	return nil
}

// 弹窗统一带 MB_SETFOREGROUND|MB_TOPMOST，避免从后台 goroutine 或托盘触发时
// 窗口落到主窗口后面、只在任务栏露出按钮。owner 不可见时退回无 owner，防止弹窗被连带隐藏。
func messageBoxOwner(owner uintptr) uintptr {
	if owner != 0 {
		visible, _, _ := procUser32IsWindowVisible.Call(owner)
		iconic, _, _ := procIsIconic.Call(owner)
		if visible == 0 || iconic != 0 {
			return 0
		}
	}
	return owner
}

func showMessageBoxFor(owner uintptr, title, text string) {
	t, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	caption, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	procUser32MessageBoxW.Call(messageBoxOwner(owner), uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(caption)),
		mbOK|mbIconInformation|mbSetForeground|mbTopmost)
}

func showMessageBox(title, text string) {
	showMessageBoxFor(0, title, text)
}

// confirmMessageBoxFor 弹带 owner 的原生确认框，用户点「是」返回 true。
func confirmMessageBoxFor(owner uintptr, title, text string) bool {
	t, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return false
	}
	caption, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	r, _, _ := procUser32MessageBoxW.Call(messageBoxOwner(owner), uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(caption)),
		mbYesNo|mbIconQuestion|mbSetForeground|mbTopmost)
	return r == 6 // IDYES
}

// confirmMessageBox 弹原生确认框，用户点「是」返回 true。
func confirmMessageBox(title, text string) bool {
	return confirmMessageBoxFor(0, title, text)
}

// acquireSingleInstance 用命名互斥量保证同一用户会话只运行一个客户端实例。
// 已存在实例时 already 为 true，调用方应提示并退出。
func acquireSingleInstance(name string) (release func(), already bool, err error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	handle, _, callErr := procKernel32CreateMutex.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if handle == 0 {
		return nil, false, fmt.Errorf("CreateMutexW: %w", callErr)
	}
	closeFn := func() {
		procKernel32CloseHandle.Call(handle)
	}
	if callErr == syscall.ERROR_ALREADY_EXISTS {
		closeFn()
		return nil, true, nil
	}
	return closeFn, false, nil
}
