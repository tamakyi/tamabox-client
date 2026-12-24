//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCloseConfigPersistence(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	if got := loadCloseConfig(keyPath); got.Action != "" {
		t.Fatalf("默认关闭偏好应为空，实际 %q", got.Action)
	}
	if err := saveCloseConfig(keyPath, closeConfig{Action: closeActionMinimize}); err != nil {
		t.Fatalf("save close config: %v", err)
	}
	if got := loadCloseConfig(keyPath); got.Action != closeActionMinimize {
		t.Fatalf("保存后应读取到 minimize，实际 %q", got.Action)
	}
	if err := saveCloseConfig(keyPath, closeConfig{Action: closeActionQuit}); err != nil {
		t.Fatalf("save close config: %v", err)
	}
	if got := loadCloseConfig(keyPath); got.Action != closeActionQuit {
		t.Fatalf("保存后应读取到 quit，实际 %q", got.Action)
	}
	if err := saveCloseConfig(keyPath, closeConfig{Action: "bogus"}); err != nil {
		t.Fatalf("save close config: %v", err)
	}
	if got := loadCloseConfig(keyPath); got.Action != "" {
		t.Fatalf("非法动作应被清空，实际 %q", got.Action)
	}
	if !strings.HasSuffix(closeConfigPath(keyPath), "close.json") {
		t.Fatalf("config path = %q", closeConfigPath(keyPath))
	}
}

func TestNormalizeCloseAction(t *testing.T) {
	cases := map[string]string{
		closeActionMinimize: closeActionMinimize,
		closeActionQuit:     closeActionQuit,
		" minimize ":        closeActionMinimize,
		"":                  "",
		"exit":              "",
	}
	for in, want := range cases {
		if got := normalizeCloseAction(in); got != want {
			t.Errorf("normalizeCloseAction(%q) = %q, want %q", in, got, want)
		}
	}
}
