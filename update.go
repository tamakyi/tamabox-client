package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	updateCheckStartupDelay = 3 * time.Second
	updateCheckTimeout      = 15 * time.Second
)

var errNoActiveSite = errors.New("还没有导入客户端密钥")

type updateNoticeState struct {
	Server  string `json:"server"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
}

func updateStatePath(keyPath string) string {
	return filepath.Join(filepath.Dir(keyPath), "update-state.json")
}

func readUpdateState(path string) updateNoticeState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return updateNoticeState{}
	}
	var st updateNoticeState
	if err := json.Unmarshal(raw, &st); err != nil {
		return updateNoticeState{}
	}
	return st
}

func writeUpdateState(path string, st updateNoticeState) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func safeDownloadURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return raw
}

func updateNoticeKind(st *clientVersionStatus) string {
	if st == nil || st.Current == "" {
		return ""
	}
	if st.Unsupported {
		return "unsupported"
	}
	if st.UpdateAvailable {
		return "update"
	}
	return ""
}

func updateNoticeVersion(st *clientVersionStatus) string {
	if st == nil {
		return ""
	}
	if strings.TrimSpace(st.Latest) != "" {
		return st.Latest
	}
	return st.Min
}

func fetchActiveVersionStatus(ctx context.Context, manager *profileManager) (*clientVersionStatus, error) {
	key, _ := manager.Active()
	if key == nil || strings.TrimSpace(key.Server) == "" {
		return nil, errNoActiveSite
	}
	info, err := fetchServerVersion(ctx, key.Server)
	if err != nil {
		return nil, errors.New("无法连接站点，请检查网络或稍后重试")
	}
	return buildVersionStatus(info), nil
}

func formatUpdateNotice(st *clientVersionStatus) (title, message, target string) {
	if st == nil {
		return "", "", ""
	}
	target = safeDownloadURL(st.DownloadURL)
	if st.Unsupported {
		title = appTitle + "：需要更新"
		if st.Latest != "" {
			message = fmt.Sprintf("当前版本 %s 已不再受支持，请升级到 %s。", st.Current, st.Latest)
		} else {
			message = fmt.Sprintf("当前版本 %s 已不再受支持，请升级到更新的版本。", st.Current)
		}
	} else {
		title = appTitle + "：发现新版本"
		message = fmt.Sprintf("发现新版本 %s（当前 %s）。", st.Latest, st.Current)
	}
	if target != "" {
		message += "点击此通知前往下载。"
	} else if st.Unsupported {
		message += "请联系站点管理员获取新版本。"
	}
	return title, message, target
}

// startStartupUpdateCheck 启动后延迟检查一次当前站点版本；同一站点同一版本只提醒一次。
func startStartupUpdateCheck(manager *profileManager, keyPath string) {
	go func() {
		timer := time.NewTimer(updateCheckStartupDelay)
		defer timer.Stop()
		<-timer.C

		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		st, err := fetchActiveVersionStatus(ctx, manager)
		if err != nil {
			return
		}
		kind := updateNoticeKind(st)
		if kind == "" {
			return
		}
		key, _ := manager.Active()
		if key == nil {
			return
		}
		state := updateNoticeState{Server: key.Server, Version: updateNoticeVersion(st), Kind: kind}
		path := updateStatePath(keyPath)
		if readUpdateState(path) == state {
			return
		}
		title, message, target := formatUpdateNotice(st)
		if !notifyDesktopWithClick(title, message, target) {
			return
		}
		_ = writeUpdateState(path, state)
	}()
}

type updateChecker struct {
	manager *profileManager
	running atomic.Bool
}

func newUpdateChecker(manager *profileManager) *updateChecker {
	return &updateChecker{manager: manager}
}

func (u *updateChecker) CheckManual() {
	if !u.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer u.running.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		st, err := fetchActiveVersionStatus(ctx, u.manager)
		if errors.Is(err, errNoActiveSite) {
			showMessageBox(appTitle, "还没有导入客户端密钥，请先导入密钥或扫码登录站点后再检查更新。")
			return
		}
		if err != nil {
			showMessageBox(appTitle, "检查更新失败："+err.Error())
			return
		}
		u.showManualResult(st)
	}()
}

func (u *updateChecker) showManualResult(st *clientVersionStatus) {
	switch updateNoticeKind(st) {
	case "unsupported":
		text := fmt.Sprintf("当前客户端版本 %s 已不再受支持。", st.Current)
		if st.Latest != "" {
			text += fmt.Sprintf("\n最新版本：%s。", st.Latest)
		} else if st.Min != "" {
			text += fmt.Sprintf("\n站点要求至少 %s。", st.Min)
		}
		u.offerDownload(text, st.DownloadURL)
	case "update":
		text := fmt.Sprintf("发现新版本 %s，当前版本 %s。", st.Latest, st.Current)
		u.offerDownload(text, st.DownloadURL)
	default:
		latest := st.Latest
		if latest == "" {
			latest = st.Current
		}
		showMessageBox(appTitle, fmt.Sprintf("当前已是最新版本（%s）。", latest))
	}
}

func (u *updateChecker) offerDownload(text, rawURL string) {
	target := safeDownloadURL(rawURL)
	if target == "" {
		showMessageBox(appTitle, text+"\n\n请联系站点管理员获取新版本。")
		return
	}
	if !confirmMessageBox(appTitle, text+"\n\n是否打开下载页面？") {
		return
	}
	if err := openExternalURL(target); err != nil {
		showMessageBox(appTitle, "无法打开下载页面："+err.Error())
	}
}
