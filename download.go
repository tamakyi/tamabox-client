package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	updateStateIdle           = "idle"
	updateStateConnecting     = "connecting"
	updateStateDownloading    = "downloading"
	updateStateSwitchingProxy = "switching_mirror"
	updateStateVerifying      = "verifying"
	updateStateRestarting     = "restarting"
	updateStateError          = "error"

	maxUpdatePackageBytes = 200 << 20

	// maxChecksumBytes 限制校验文件大小；正常 sha256sum 文件只有一两行。
	maxChecksumBytes = 4096
	// maxChecksumRedirects 限制校验文件的重定向次数（GitHub Release 资产会 302 到 CDN）。
	maxChecksumRedirects = 5
)

var errDownloadSlow = errors.New("download too slow")

var errDownloadBothSlow = errors.New("直连与加速镜像下载均较慢")

// updateDownloadMirrors 内置的 GitHub 下载加速镜像前缀（把原始 Release 地址拼在前缀后）。
// 直连下载过慢或失败时按顺序尝试；可通过编辑此列表增删，镜像均需配合 SHA-256 校验。
var updateDownloadMirrors = []string{
	"https://gh-proxy.com/",
	"https://ghfast.top/",
	"https://ghproxy.net/",
	"https://github.moeyy.xyz/",
}

type updateSpec struct {
	Version     string
	DownloadURL string
	ChecksumURL string
}

type updateSnapshot struct {
	State            string `json:"state"`
	Version          string `json:"version"`
	Downloaded       int64  `json:"downloaded"`
	Total            int64  `json:"total"`
	Percent          int    `json:"percent"`
	Speed            int64  `json:"speed"`
	MirrorUsed       bool   `json:"mirror_used"`
	ChecksumVerified bool   `json:"checksum_verified"`
	SlowWarning      bool   `json:"slow_warning"`
	ReleaseURL       string `json:"release_url,omitempty"`
	Message          string `json:"message"`
	Error            string `json:"error,omitempty"`
}

type updateHooks struct {
	open      func(pageURL string)
	terminate func()
}

type updateService struct {
	mu        sync.Mutex
	state     updateSnapshot
	pending   *updateSpec
	last      *updateSpec
	running   bool
	gen       int
	cancel    context.CancelFunc
	localBase string
	hooks     updateHooks

	mirrors      []string
	updatesDir   func() (string, error)
	apply        func(downloaded string, spec updateSpec) error
	slowWindow   time.Duration
	minSpeed     int64
	slowMinSize  int64
	stallTimeout time.Duration
}

func newUpdateService() *updateService {
	return &updateService{
		state:        updateSnapshot{State: updateStateIdle, Percent: -1},
		mirrors:      append([]string(nil), updateDownloadMirrors...),
		updatesDir:   defaultUpdatesDir,
		apply:        defaultApplyUpdate,
		slowWindow:   6 * time.Second,
		minSpeed:     32 * 1024,
		slowMinSize:  256 * 1024,
		stallTimeout: 12 * time.Second,
	}
}

var desktopUpdates = newUpdateService()

// SetUI 绑定主窗口页面跳转与退出回调；必须在启动检查与托盘创建前调用。
func (s *updateService) SetUI(localBase string, open func(string), terminate func()) {
	s.mu.Lock()
	s.localBase = strings.TrimRight(localBase, "/") + "/"
	s.hooks = updateHooks{open: open, terminate: terminate}
	s.mu.Unlock()
}

func (s *updateService) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localBase != "" && s.hooks.open != nil && s.hooks.terminate != nil
}

func (s *updateService) PageURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localBase + "update"
}

func sanitizeVersionName(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "latest"
	}
	return out
}

// Prepare 暂存待更新的版本信息，供下载页加载后启动下载或重试。
func (s *updateService) Prepare(spec updateSpec) bool {
	downloadURL := safeDownloadURL(spec.DownloadURL)
	if downloadURL == "" {
		return false
	}
	clean := updateSpec{
		Version:     sanitizeVersionName(spec.Version),
		DownloadURL: downloadURL,
		ChecksumURL: safeDownloadURL(spec.ChecksumURL),
	}
	s.mu.Lock()
	s.pending = &clean
	s.last = &clean
	s.mu.Unlock()
	return true
}

func (s *updateService) prepareFromStatus(st *clientVersionStatus) bool {
	if st == nil || !updateCanAutoApply(st) {
		return false
	}
	return s.Prepare(updateSpec{
		Version:     st.Latest,
		DownloadURL: st.DownloadURL,
		ChecksumURL: st.ChecksumURL,
	})
}

// OpenPage 准备更新并打开内置下载进度页。
func (s *updateService) OpenPage(st *clientVersionStatus) bool {
	if !s.prepareFromStatus(st) {
		return false
	}
	s.mu.Lock()
	open := s.hooks.open
	page := ""
	if s.localBase != "" {
		page = s.localBase + "update"
	}
	s.mu.Unlock()
	if open == nil || page == "" {
		return false
	}
	open(page)
	return true
}

func (s *updateService) Snapshot() updateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Start 开始下载；spec 为 nil 时使用 Prepare 暂存（或上次失败）的参数。
func (s *updateService) Start(spec *updateSpec) (updateSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.state, nil
	}
	var chosen updateSpec
	switch {
	case spec != nil:
		downloadURL := safeDownloadURL(spec.DownloadURL)
		if downloadURL == "" {
			return s.state, errors.New("下载地址无效")
		}
		chosen = updateSpec{
			Version:     sanitizeVersionName(spec.Version),
			DownloadURL: downloadURL,
			ChecksumURL: safeDownloadURL(spec.ChecksumURL),
		}
	case s.pending != nil:
		chosen = *s.pending
	case s.last != nil:
		chosen = *s.last
	default:
		return s.state, errors.New("没有待下载的更新")
	}
	clean := chosen
	s.pending = &clean
	s.last = &clean
	s.running = true
	s.gen++
	gen := s.gen
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.state = updateSnapshot{
		State:   updateStateConnecting,
		Version: clean.Version,
		Percent: -1,
		Message: "正在连接下载服务器…",
	}
	snap := s.state
	go s.run(ctx, gen, clean)
	return snap, nil
}

func (s *updateService) Retry() (updateSnapshot, error) {
	return s.Start(nil)
}

func (s *updateService) finish(gen int) {
	s.mu.Lock()
	if s.gen == gen {
		s.running = false
		if s.cancel != nil {
			s.cancel()
			s.cancel = nil
		}
	}
	s.mu.Unlock()
}

func (s *updateService) updateState(gen int, fn func(st *updateSnapshot)) {
	s.mu.Lock()
	if s.gen == gen {
		fn(&s.state)
	}
	s.mu.Unlock()
}

func (s *updateService) fail(gen int, message string) {
	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateError
		st.Error = message
		st.Message = "下载失败"
		st.Speed = 0
		st.ReleaseURL = ""
	})
}

func (s *updateService) failDownload(gen int, message string) {
	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateError
		st.Error = message
		st.Message = "下载失败"
		st.Speed = 0
		st.ReleaseURL = githubClientReleaseURL
	})
}

// failChecksum 用于完整性校验相关失败：保留可读原因，给出 GitHub Release 手动下载入口，
// 并确保 ChecksumVerified 为 false（绝不会进入 apply 流程）。
func (s *updateService) failChecksum(gen int, message string) {
	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateError
		st.Error = message
		st.Message = "校验未通过，已取消自动更新"
		st.Speed = 0
		st.ChecksumVerified = false
		st.ReleaseURL = githubClientReleaseURL
	})
}

func (s *updateService) run(ctx context.Context, gen int, spec updateSpec) {
	defer s.finish(gen)

	// fail-closed：没有独立可信的校验文件、取不到或解析不了期望哈希时，绝不下载/替换。
	// 期望哈希只能从原始 ChecksumURL 直连获取，加速镜像只允许下载安装包本身。
	checksumURL, err := trustedChecksumURL(spec.ChecksumURL, spec.DownloadURL)
	if err != nil {
		s.failChecksum(gen, "已取消自动更新："+err.Error())
		return
	}
	s.updateState(gen, func(st *updateSnapshot) {
		st.Message = "正在获取安装包校验文件…"
	})
	expected, err := fetchExpectedSHA256(ctx, checksumURL)
	if err != nil {
		if ctx.Err() != nil {
			s.failChecksum(gen, "已取消自动更新：获取校验文件超时")
		} else {
			s.failChecksum(gen, "无法获取安装包校验文件，已取消自动更新："+err.Error())
		}
		return
	}

	dir, err := s.updatesDir()
	if err != nil {
		s.fail(gen, "无法准备更新目录："+err.Error())
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.fail(gen, "无法创建更新目录："+err.Error())
		return
	}
	base := "tamabox-client-" + sanitizeVersionName(spec.Version)
	part := filepath.Join(dir, base+".exe.part")
	final := filepath.Join(dir, base+".exe")
	_ = os.Remove(part)

	outcome, err := s.downloadWithFallback(ctx, gen, spec, part)
	if err != nil {
		_ = os.Remove(part)
		if ctx.Err() != nil {
			s.fail(gen, "下载已取消")
		} else {
			s.failDownload(gen, friendlyDownloadError(err))
		}
		return
	}
	_ = os.Remove(final)
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		s.fail(gen, "保存安装包失败："+err.Error())
		return
	}

	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateVerifying
		st.Message = "正在校验安装包…"
	})
	if expected == "" || !strings.EqualFold(expected, outcome.sha256Hex) {
		_ = os.Remove(final)
		s.failChecksum(gen, "安装包 SHA-256 校验失败，已删除下载文件")
		return
	}
	verified := true

	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateRestarting
		st.Downloaded = outcome.bytes
		if st.Total <= 0 {
			st.Total = outcome.bytes
		}
		st.Percent = 100
		st.Speed = 0
		st.MirrorUsed = outcome.mirrorUsed
		st.ChecksumVerified = verified
		st.SlowWarning = false
		st.Message = "下载完成，正在关闭并替换原程序…"
	})
	if err := s.applyPackage(final, spec); err != nil {
		s.fail(gen, "无法启动自动更新："+err.Error())
		return
	}

	s.mu.Lock()
	terminate := s.hooks.terminate
	s.mu.Unlock()
	if terminate != nil {
		time.Sleep(600 * time.Millisecond)
		terminate()
	}
}

func (s *updateService) applyPackage(downloaded string, spec updateSpec) error {
	s.mu.Lock()
	apply := s.apply
	s.mu.Unlock()
	if apply == nil {
		return errors.New("更新应用器未配置")
	}
	return apply(downloaded, spec)
}

type downloadOutcome struct {
	bytes      int64
	sha256Hex  string
	mirrorUsed bool
}

func mirrorDownloadURL(prefix, raw string) string {
	if strings.TrimSpace(prefix) == "" {
		return ""
	}
	return strings.TrimRight(prefix, "/") + "/" + raw
}

func (s *updateService) downloadWithFallback(ctx context.Context, gen int, spec updateSpec, dest string) (*downloadOutcome, error) {
	out, directErr := s.attempt(ctx, gen, spec, dest, spec.DownloadURL, len(s.mirrors) > 0)
	if directErr == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(s.mirrors) == 0 {
		return nil, directErr
	}
	directSlow := errors.Is(directErr, errDownloadSlow)
	lastErr := directErr
	mirrorSlow := false
	for i, prefix := range s.mirrors {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		mirrored := mirrorDownloadURL(prefix, spec.DownloadURL)
		if mirrored == "" {
			continue
		}
		s.updateState(gen, func(st *updateSnapshot) {
			st.State = updateStateSwitchingProxy
			st.MirrorUsed = true
			st.Downloaded = 0
			st.Percent = -1
			st.Speed = 0
			st.SlowWarning = false
			switch {
			case i > 0:
				st.Message = "当前镜像较慢或不可用，正在尝试下一个加速镜像…"
			case directSlow:
				st.Message = "检测到直连下载较慢，正在使用国内镜像重试…"
			default:
				st.Message = "直连失败，正在使用国内镜像重试…"
			}
		})
		_ = os.Remove(dest)
		out2, err2 := s.attempt(ctx, gen, spec, dest, mirrored, true)
		if err2 == nil {
			return out2, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err2, errDownloadSlow) {
			mirrorSlow = true
		}
		lastErr = err2
	}
	if directSlow && mirrorSlow {
		return nil, errDownloadBothSlow
	}
	if directSlow {
		return nil, errors.New("直连下载较慢且加速镜像均不可用")
	}
	if mirrorSlow {
		return nil, errors.New("直连不可用且加速镜像下载较慢")
	}
	return nil, lastErr
}

// attempt 执行一次下载尝试。sourceURL 为本次请求的实际地址（直连或镜像）。
// abortOnSlow 为 true 时，下载持续低于阈值会中断并返回 errDownloadSlow。
func (s *updateService) attempt(ctx context.Context, gen int, spec updateSpec, dest, sourceURL string, abortOnSlow bool) (*downloadOutcome, error) {
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()

	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return nil, err
	}
	setClientHeaders(req)
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("网络错误：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载地址返回 HTTP %d", resp.StatusCode)
	}
	total := resp.ContentLength
	if total > maxUpdatePackageBytes {
		return nil, errors.New("安装包超过大小限制")
	}

	s.updateState(gen, func(st *updateSnapshot) {
		st.State = updateStateDownloading
		st.Total = total
		st.Percent = -1
		st.Downloaded = 0
		st.Speed = 0
		st.SlowWarning = false
		st.Message = "正在下载更新…"
	})

	_ = os.Remove(dest)
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建临时文件失败：%w", err)
	}
	fileClosed := false
	closeFile := func() {
		if !fileClosed {
			fileClosed = true
			_ = f.Close()
		}
	}
	defer closeFile()

	hasher := sha256.New()
	start := time.Now()
	var downloaded int64
	lastByteNano := start.UnixNano()
	var slowAborted int32
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		warned := false
		for {
			select {
			case <-stopWatch:
				return
			case <-attemptCtx.Done():
				return
			case <-ticker.C:
			}
			elapsed := time.Since(start)
			bytesDone := atomic.LoadInt64(&downloaded)
			speed := float64(bytesDone) / elapsed.Seconds()
			small := total > 0 && total < s.slowMinSize
			if small || elapsed < s.slowWindow {
				continue
			}
			last := time.Unix(0, atomic.LoadInt64(&lastByteNano))
			stalled := s.stallTimeout > 0 && time.Since(last) > s.stallTimeout && (total < 0 || bytesDone < total)
			if speed >= float64(s.minSpeed) && !stalled {
				continue
			}
			if abortOnSlow {
				atomic.StoreInt32(&slowAborted, 1)
				cancelAttempt()
				return
			}
			if !warned {
				warned = true
				s.updateState(gen, func(st *updateSnapshot) {
					st.SlowWarning = true
					st.Message = "下载速度较慢，继续直连下载…"
				})
			}
		}
	}()

	buf := make([]byte, 32*1024)
	var readErr error
	var lastEmit time.Time
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if atomic.LoadInt32(&slowAborted) == 1 {
				break
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				readErr = fmt.Errorf("写入临时文件失败：%w", werr)
				break
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			if downloaded > maxUpdatePackageBytes {
				readErr = errors.New("安装包超过大小限制")
				break
			}
			atomic.StoreInt64(&downloaded, downloaded)
			atomic.StoreInt64(&lastByteNano, time.Now().UnixNano())
			now := time.Now()
			if !lastEmit.IsZero() && now.Sub(lastEmit) < 100*time.Millisecond && (total < 0 || downloaded < total) {
				continue
			}
			lastEmit = now
			elapsed := now.Sub(start).Seconds()
			speed := int64(0)
			if elapsed > 0 {
				speed = int64(float64(downloaded) / elapsed)
			}
			percent := -1
			if total > 0 {
				percent = int(downloaded * 100 / total)
				if percent > 100 {
					percent = 100
				}
			}
			s.updateState(gen, func(st *updateSnapshot) {
				st.Downloaded = downloaded
				st.Total = total
				st.Percent = percent
				st.Speed = speed
			})
		}
		if rerr != nil {
			if rerr != io.EOF {
				readErr = rerr
			}
			break
		}
	}

	close(stopWatch)
	<-watchDone
	closeFile()

	if atomic.LoadInt32(&slowAborted) == 1 {
		return nil, errDownloadSlow
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if readErr != nil {
		return nil, readErr
	}
	if total >= 0 && downloaded != total {
		return nil, fmt.Errorf("下载不完整（%d / %d 字节）", downloaded, total)
	}
	return &downloadOutcome{
		bytes:      downloaded,
		sha256Hex:  hex.EncodeToString(hasher.Sum(nil)),
		mirrorUsed: sourceURL != spec.DownloadURL,
	}, nil
}

func friendlyDownloadError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errDownloadBothSlow) {
		return "直连与加速镜像下载均较慢，请点击下方链接到 GitHub Releases 手动下载更新"
	}
	if errors.Is(err, errDownloadSlow) {
		return "下载速度过慢，请点击下方链接到 GitHub Releases 手动下载更新"
	}
	msg := err.Error()
	if msg == "" {
		return "下载失败"
	}
	return msg
}

func (s *updateService) expectedSHA256(ctx context.Context, checksumURL string) (string, error) {
	// 只允许直连原始 ChecksumURL；镜像只能下载安装包，绝不能用镜像提供的哈希做信任根。
	return fetchExpectedSHA256(ctx, checksumURL)
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// isGitHubOfficialHost 判断是否 GitHub 官方 HTTPS 资产域名（校验文件的信任来源之一）。
func isGitHubOfficialHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	switch h {
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return strings.HasSuffix(h, ".githubusercontent.com")
}

func sameURLOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) || !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return port(a) == port(b)
}

// trustedChecksumURL 校验收到的 ChecksumURL 是否可以作为期望哈希的信任来源：
//   - 必须存在且为合法 http(s) 地址；
//   - 非本机回环必须使用 HTTPS（回环 http 只用于单测/本地 httptest）；
//   - 只允许与原始下载地址同源的地址，或 GitHub 官方域名；
//   - 加速镜像前缀生成的地址永远不在可信集合内（镜像只下载安装包）。
func trustedChecksumURL(checksumURL, downloadURL string) (string, error) {
	cu := safeDownloadURL(checksumURL)
	if cu == "" {
		return "", errors.New("缺少独立的校验文件地址（ChecksumURL），无法验证安装包完整性")
	}
	cparsed, err := url.Parse(cu)
	if err != nil || cparsed.Host == "" || cparsed.User != nil || cparsed.Fragment != "" || cparsed.Opaque != "" {
		return "", errors.New("校验文件地址无效")
	}
	chost := strings.ToLower(cparsed.Hostname())
	switch {
	case isLoopbackHost(chost):
		return cu, nil
	case cparsed.Scheme != "https":
		return "", errors.New("校验文件地址必须使用 HTTPS")
	case isGitHubOfficialHost(chost):
		return cu, nil
	}
	dparsed, err := url.Parse(safeDownloadURL(downloadURL))
	if err != nil || dparsed.Host == "" || dparsed.Scheme != "https" {
		return "", errors.New("安装包下载地址不是可信的 HTTPS 来源，无法确认校验文件可信")
	}
	if !sameURLOrigin(cparsed, dparsed) {
		return "", fmt.Errorf("校验文件来源（%s）与安装包来源不同源，也不是 GitHub 官方地址，已拒绝", chost)
	}
	return cu, nil
}

// checksumRedirectPolicy 限制校验文件重定向：只允许继续访问原始主机、GitHub 官方域名
// 或本机回环地址，防止同源校验地址把请求重定向到第三方（镜像）取哈希。
func checksumRedirectPolicy(initial *url.URL) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxChecksumRedirects {
			return errors.New("校验文件重定向次数过多")
		}
		host := strings.ToLower(req.URL.Hostname())
		if req.URL.Scheme == "http" && !isLoopbackHost(host) {
			return errors.New("校验文件被重定向到不安全的 HTTP 地址")
		}
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return errors.New("校验文件被重定向到不支持的地址")
		}
		if isLoopbackHost(host) || isGitHubOfficialHost(host) {
			return nil
		}
		if initial != nil && strings.EqualFold(host, initial.Hostname()) {
			return nil
		}
		return fmt.Errorf("校验文件被重定向到不受信任的来源（%s）", host)
	}
}

func fetchExpectedSHA256(ctx context.Context, checksumURL string) (string, error) {
	parsed, err := url.Parse(checksumURL)
	if err != nil || parsed.Host == "" {
		return "", errors.New("校验文件地址无效")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, checksumURL, nil)
	if err != nil {
		return "", errors.New("校验文件地址无效")
	}
	setClientHeaders(req)
	req.Header.Set("Accept", "text/plain, application/octet-stream;q=0.9, */*;q=0.5")
	hc := &http.Client{Transport: clientTransport, CheckRedirect: checksumRedirectPolicy(parsed)}
	resp, err := hc.Do(req)
	if err != nil {
		if reqCtx.Err() != nil {
			return "", errors.New("获取校验文件超时")
		}
		return "", fmt.Errorf("获取校验文件失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("校验文件返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取校验文件失败：%v", err)
	}
	if len(body) > maxChecksumBytes {
		return "", errors.New("校验文件格式无效")
	}
	var hash string
	if fields := strings.Fields(string(body)); len(fields) > 0 {
		hash = strings.ToLower(fields[0])
		if _, err := hex.DecodeString(hash); err != nil || len(hash) != 64 {
			return "", errors.New("校验文件格式无效")
		}
	} else {
		return "", errors.New("校验文件格式无效")
	}
	return hash, nil
}

func defaultUpdatesDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return "", errors.New("无法获取本地缓存目录")
	}
	return filepath.Join(dir, "TamaBox", "updates"), nil
}

func cleanupUpdateCache() {
	dir, err := defaultUpdatesDir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

func ensureDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".tb-update-*.tmp")
	if err != nil {
		return errors.New("程序目录不可写，请以管理员身份运行或手动替换")
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// defaultApplyUpdate 启动已下载的新版本进入 --apply-update 模式：等待旧进程退出后
// 复制自身覆盖旧程序并带原参数重新启动，然后旧进程由调用方终止。
func defaultApplyUpdate(downloaded string, spec updateSpec) error {
	target, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位当前程序失败：%w", err)
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	if err := ensureDirWritable(filepath.Dir(target)); err != nil {
		return err
	}
	plan := &applyUpdatePlan{
		Target:     target,
		WaitPID:    os.Getpid(),
		LaunchArgs: filterApplyUpdateArgs(os.Args[1:]),
	}
	args, err := encodeApplyUpdateArgs(plan)
	if err != nil {
		return err
	}
	cmd := exec.Command(downloaded, args...)
	cmd.Dir = filepath.Dir(target)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动更新程序失败：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}
