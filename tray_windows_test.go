//go:build windows

package main

import (
	"testing"
	"unsafe"
)

func TestNotifyIconDataLayout(t *testing.T) {
	// 64 位下 NOTIFYICONDATAW 为 976 字节；布局错了 Shell_NotifyIconW 会静默失败。
	if got := unsafe.Sizeof(notifyIconData{}); got != 976 {
		t.Fatalf("notifyIconData size = %d, want 976", got)
	}
}

func TestLoadLogoIconFromEmbeddedICO(t *testing.T) {
	for _, size := range []int{16, 32} {
		icon, err := loadIconFromICO(logoICO, size)
		if err != nil {
			t.Fatalf("load %dpx icon: %v", size, err)
		}
		if icon == 0 {
			t.Fatalf("load %dpx icon returned zero handle", size)
		}
		procDestroyIcon.Call(icon)
	}
}

func TestWindowProcCallbackDefined(t *testing.T) {
	if mainWndProc == 0 {
		t.Fatal("mainWndProc callback not initialized")
	}
}
