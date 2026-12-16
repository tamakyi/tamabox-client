package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type windowSizeConfig struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// windowConfigPath 窗口尺寸配置与密钥文件放在同一目录（默认为 <配置目录>/TamaBox/window.json）。
func windowConfigPath(keyPath string) string {
	return filepath.Join(filepath.Dir(keyPath), "window.json")
}

func clampWindowSize(w, h int) (int, int) {
	if w <= 0 {
		w = defaultWindowW
	}
	if h <= 0 {
		h = defaultWindowH
	}
	if w < 640 {
		w = 640
	}
	if h < 480 {
		h = 480
	}
	if w > 4096 {
		w = 4096
	}
	if h > 3072 {
		h = 3072
	}
	return w, h
}

func loadWindowSize(path string) (int, int) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return defaultWindowW, defaultWindowH
	}
	var cfg windowSizeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return defaultWindowW, defaultWindowH
	}
	return clampWindowSize(cfg.Width, cfg.Height)
}

func saveWindowSize(path string, w, h int) error {
	w, h = clampWindowSize(w, h)
	if w == defaultWindowW && h == defaultWindowH {
		// 默认尺寸无需落盘，避免首次启动就写配置。
		return nil
	}
	payload, err := json.MarshalIndent(windowSizeConfig{Width: w, Height: h}, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0o600)
}
