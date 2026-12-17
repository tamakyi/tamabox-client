//go:build !windows

package main

import "errors"

// 非 Windows 环境不提供托盘与系统通知，保持接口一致便于跨平台编译。
func StartDesktopTray(hwnd uintptr, localBase string, navigate func(string), quit func(), onClose func(), checkUpdate func()) (trayHandle, error) {
	return nil, errors.New("当前平台不支持托盘")
}

func notifyDesktop(title, message string) {}

func notifyDesktopWithClick(title, message, target string) bool { return false }

func showExistingInstanceWindow() bool { return false }
