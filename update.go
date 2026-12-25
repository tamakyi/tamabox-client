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
	"sync"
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
	server := ""
	if key, _ := manager.Active(); key != nil {
		server = strings.TrimSpace(key.Server)
	}
	if server == "" {
		return nil, errNoActiveSite
	}
	return fetchVersionStatus(ctx, server)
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
		message += "点击此通知立即下载更新。"
	} else if st.Unsupported {
		message += "请联系站点管理员获取新版本。"
	}
	return title, message, target
}

// updateCanAutoApply 判断该更新是否具备自动下载/替换的完整条件：有下载地址，且校验文件
// 地址来自可信直连来源（原始同源或 GitHub 官方，绝不经镜像）。不满足时只能引导用户到
// GitHub Releases 手动下载，不能把无校验的更新显示为可自动更新。
func updateCanAutoApply(st *clientVersionStatus) bool {
	if st == nil || safeDownloadURL(st.DownloadURL) == "" {
		return false
	}
	_, err := trustedChecksumURL(st.ChecksumURL, st.DownloadURL)
	return err == nil
}

// startStartupUpdateCheck 启动后延迟检查一次当前站点版本；同一站点同一版本只提醒一次。
func (u *updateChecker) StartStartupCheck(keyPath string) {
	go func() {
		timer := time.NewTimer(updateCheckStartupDelay)
		defer timer.Stop()
		<-timer.C

		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		st, err := u.check(ctx)
		if err != nil {
			return
		}
		kind := updateNoticeKind(st)
		if kind == "" {
			return
		}
		stateServer := "github"
		if key, _ := u.manager.Active(); key != nil && strings.TrimSpace(key.Server) != "" {
			stateServer = key.Server
		}
		state := updateNoticeState{Server: stateServer, Version: updateNoticeVersion(st), Kind: kind}
		path := updateStatePath(keyPath)
		if readUpdateState(path) == state {
			return
		}
		title, message, target := formatUpdateNotice(st)
		if target != "" && updateCanAutoApply(st) && desktopUpdates.Available() &&
			desktopUpdates.Prepare(updateSpec{Version: st.Latest, DownloadURL: st.DownloadURL, ChecksumURL: st.ChecksumURL}) {
			target = desktopUpdates.PageURL()
		}
		if !notifyDesktopWithClick(title, message, target) {
			return
		}
		_ = writeUpdateState(path, state)
	}()
}

type updateChecker struct {
	manager *profileManager

	uiMu      sync.RWMutex
	runOnUI   func(func())
	ownerHWND func() uintptr
	beginUI   func()
	endUI     func()

	manualRunning atomic.Bool
	mu            sync.Mutex
	running       bool
	waitCh        chan struct{}
	cacheAt       time.Time
	cacheServer   string
	cacheStatus   *clientVersionStatus
	cacheErr      error
}

const updateCheckCacheTTL = 30 * time.Second

func newUpdateChecker(manager *profileManager) *updateChecker {
	return &updateChecker{manager: manager}
}

// SetUI 绑定主窗口调度与检查中提示；未绑定时在当前线程直接执行（供测试/非 Windows 使用）。
func (u *updateChecker) SetUI(runOnUI func(func()), owner func() uintptr, begin, end func()) {
	u.uiMu.Lock()
	u.runOnUI, u.ownerHWND, u.beginUI, u.endUI = runOnUI, owner, begin, end
	u.uiMu.Unlock()
}

func (u *updateChecker) dispatch(fn func()) {
	u.uiMu.RLock()
	run := u.runOnUI
	u.uiMu.RUnlock()
	if run != nil {
		run(fn)
		return
	}
	fn()
}

func (u *updateChecker) dialogOwner() uintptr {
	u.uiMu.RLock()
	fn := u.ownerHWND
	u.uiMu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

func (u *updateChecker) beginChecking() {
	u.uiMu.RLock()
	fn := u.beginUI
	u.uiMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (u *updateChecker) endChecking() {
	u.uiMu.RLock()
	fn := u.endUI
	u.uiMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// check 合并并发检查并短暂缓存结果，避免启动检查与手动检查重复请求 GitHub 和站点。
func (u *updateChecker) check(ctx context.Context) (*clientVersionStatus, error) {
	server := ""
	if key, _ := u.manager.Active(); key != nil {
		server = strings.TrimSpace(key.Server)
	}
	if server == "" {
		return nil, errNoActiveSite
	}
	u.mu.Lock()
	if u.running {
		ch := u.waitCh
		u.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		u.mu.Lock()
		st, err := u.cacheStatus, u.cacheErr
		u.mu.Unlock()
		return st, err
	}
	if u.cacheStatus != nil || u.cacheErr != nil {
		if u.cacheServer == server && time.Since(u.cacheAt) < updateCheckCacheTTL {
			st, err := u.cacheStatus, u.cacheErr
			u.mu.Unlock()
			return st, err
		}
	}
	u.running = true
	ch := make(chan struct{})
	u.waitCh = ch
	u.mu.Unlock()

	st, err := fetchActiveVersionStatus(ctx, u.manager)
	u.mu.Lock()
	u.running = false
	u.cacheAt = time.Now()
	u.cacheServer = server
	u.cacheStatus = st
	u.cacheErr = err
	close(ch)
	u.mu.Unlock()
	return st, err
}

const updateCheckMinFeedback = 450 * time.Millisecond

func (u *updateChecker) CheckManual() {
	if !u.manualRunning.CompareAndSwap(false, true) {
		u.dispatch(u.beginChecking)
		return
	}
	u.dispatch(u.beginChecking)
	started := time.Now()
	go func() {
		defer u.manualRunning.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		st, err := u.check(ctx)
		if wait := updateCheckMinFeedback - time.Since(started); wait > 0 {
			time.Sleep(wait)
		}
		u.dispatch(func() {
			u.endChecking()
			owner := u.dialogOwner()
			if errors.Is(err, errNoActiveSite) {
				showMessageBoxFor(owner, appTitle, "还没有导入客户端密钥，请先导入密钥或扫码登录站点后再检查更新。")
				return
			}
			if err != nil {
				showMessageBoxFor(owner, appTitle, "检查更新失败："+err.Error())
				return
			}
			u.showManualResult(owner, st)
		})
	}()
}

func (u *updateChecker) showManualResult(owner uintptr, st *clientVersionStatus) {
	switch updateNoticeKind(st) {
	case "unsupported":
		text := fmt.Sprintf("当前客户端版本 %s 已不再受支持。", st.Current)
		if st.Latest != "" {
			text += fmt.Sprintf("\n最新版本：%s。", st.Latest)
		} else if st.Min != "" {
			text += fmt.Sprintf("\n站点要求至少 %s。", st.Min)
		}
		u.offerUpdate(owner, text, st)
	case "update":
		text := fmt.Sprintf("发现新版本 %s，当前版本 %s。", st.Latest, st.Current)
		u.offerUpdate(owner, text, st)
	default:
		latest := st.Latest
		if latest == "" {
			latest = st.Current
		}
		showMessageBoxFor(owner, appTitle, fmt.Sprintf("当前已是最新版本（%s）。", latest))
	}
}

func (u *updateChecker) offerUpdate(owner uintptr, text string, st *clientVersionStatus) {
	target := safeDownloadURL(st.DownloadURL)
	if target == "" {
		showMessageBoxFor(owner, appTitle, text+"\n\n请联系站点管理员获取新版本。")
		return
	}
	if desktopUpdates.Available() && updateCanAutoApply(st) {
		if !confirmMessageBoxFor(owner, appTitle, text+"\n\n是否立即下载并自动更新？") {
			return
		}
		if desktopUpdates.OpenPage(st) {
			return
		}
	}
	if !confirmMessageBoxFor(owner, appTitle, text+"\n\n是否打开下载页面？") {
		return
	}
	if err := openExternalURL(target); err != nil {
		showMessageBoxFor(owner, appTitle, "无法打开下载页面："+err.Error())
	}
}
