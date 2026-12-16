//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"
	"unsafe"
)

func TestTaskDialogConfigLayout(t *testing.T) {
	// commctrl.h 用 pshpack1 打包：x64 下 TASKDIALOGCONFIG=160 字节、TASKDIALOG_BUTTON=12 字节。
	if taskDialogConfigSize != 160 {
		t.Fatalf("taskDialogConfigSize = %d, want 160", taskDialogConfigSize)
	}
	if taskDialogButtonSize != 12 {
		t.Fatalf("taskDialogButtonSize = %d, want 12", taskDialogButtonSize)
	}
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("仅在 64 位布局下验证")
	}
}

func TestShortcutConfigPersistence(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	if got := loadShortcutConfig(keyPath); got.DontAsk {
		t.Fatal("默认配置不应标记为不再询问")
	}
	if err := saveShortcutConfig(keyPath, shortcutConfig{DontAsk: true}); err != nil {
		t.Fatalf("save shortcut config: %v", err)
	}
	if got := loadShortcutConfig(keyPath); !got.DontAsk {
		t.Fatal("保存后应读取到 dont_ask=true")
	}
	if !strings.HasSuffix(shortcutConfigPath(keyPath), "shortcut.json") {
		t.Fatalf("config path = %q", shortcutConfigPath(keyPath))
	}
}

func TestDesktopShortcutPath(t *testing.T) {
	path, err := desktopShortcutPath()
	if err != nil {
		t.Skipf("当前环境无法获取桌面目录: %v", err)
	}
	if !strings.HasSuffix(path, ".lnk") || !strings.Contains(path, appTitle) {
		t.Fatalf("desktop shortcut path = %q", path)
	}
}
