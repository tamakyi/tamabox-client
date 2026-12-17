package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	staticManifestMaxBytes = 2 << 20
	staticMaxFiles         = 2000
	staticMaxFileSize      = 10 << 20
	staticMaxTotalSize     = 50 << 20
	staticSyncRetry        = 5 * time.Minute
	staticSyncInterval     = 10 * time.Minute
)

type staticManifestFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type staticManifest struct {
	Version string                        `json:"version"`
	Digest  string                        `json:"digest"`
	Files   map[string]staticManifestFile `json:"files"`
}

type assetCacheMeta struct {
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

func validHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func validBundleVersion(v string) bool {
	if v == "" || len(v) > 64 || strings.HasPrefix(v, ".") {
		return false
	}
	for _, r := range v {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func bundleDirName(version, digest string) string {
	if len(digest) < 12 {
		return version
	}
	return version + "-" + digest[:12]
}

func computeStaticManifestDigest(files map[string]staticManifestFile) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		f := files[name]
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\n", name, f.SHA256, f.Size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validateStaticManifest(m *staticManifest) error {
	if m == nil {
		return errors.New("静态资源清单为空")
	}
	if !validBundleVersion(m.Version) {
		return errors.New("静态资源版本号无效")
	}
	if !validHexSHA256(m.Digest) {
		return errors.New("静态资源清单摘要无效")
	}
	if len(m.Files) == 0 || len(m.Files) > staticMaxFiles {
		return errors.New("静态资源清单文件数量异常")
	}
	var total int64
	for name, f := range m.Files {
		if !validAssetRelPath(name) {
			return fmt.Errorf("静态资源清单包含非法路径：%q", name)
		}
		if !validHexSHA256(f.SHA256) || f.Size < 0 || f.Size > staticMaxFileSize {
			return fmt.Errorf("静态资源条目异常：%s", name)
		}
		total += f.Size
		if total > staticMaxTotalSize {
			return errors.New("静态资源清单总体积超限")
		}
	}
	if computeStaticManifestDigest(m.Files) != m.Digest {
		return errors.New("静态资源清单摘要不匹配")
	}
	return nil
}

func readAssetCacheMeta(dir string) (assetCacheMeta, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, ".ready"))
	if err != nil {
		return assetCacheMeta{}, false
	}
	var meta assetCacheMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return assetCacheMeta{}, false
	}
	if !validBundleVersion(meta.Version) || !validHexSHA256(meta.Digest) {
		return assetCacheMeta{}, false
	}
	return meta, true
}

func findCachedBundle(baseDir, version, digest string) (string, bool) {
	dir := filepath.Join(baseDir, bundleDirName(version, digest))
	meta, ok := readAssetCacheMeta(dir)
	if !ok || meta.Version != version || meta.Digest != digest {
		return "", false
	}
	return dir, true
}

func resolveSameOriginURL(server, ref string) (string, error) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(server), "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", errors.New("站点地址无效")
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", errors.New("资源清单地址无效")
	}
	resolved := base.ResolveReference(r)
	if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) {
		return "", errors.New("资源清单必须与站点同源")
	}
	return resolved.String(), nil
}

func fetchStaticManifest(ctx context.Context, server, manifestPath string) (*staticManifest, []byte, error) {
	target, err := resolveSameOriginURL(server, manifestPath)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return nil, nil, errors.New("无法获取静态资源清单")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("静态资源清单返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, staticManifestMaxBytes+1))
	if err != nil {
		return nil, nil, errors.New("读取静态资源清单失败")
	}
	if len(raw) > staticManifestMaxBytes {
		return nil, nil, errors.New("静态资源清单过大")
	}
	var m staticManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, errors.New("静态资源清单格式无效")
	}
	if err := validateStaticManifest(&m); err != nil {
		return nil, nil, err
	}
	return &m, raw, nil
}

func assetURLFor(server, rel, version string) (string, error) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(server), "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", errors.New("站点地址无效")
	}
	u := *base
	u.Path = "/static/" + rel
	u.RawQuery = "v=" + url.QueryEscape(version)
	return u.String(), nil
}

func copyLocalAssetIfMatching(roots []string, rel string, want staticManifestFile, dest string) bool {
	for _, root := range roots {
		src := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() || info.Size() != want.Size {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil || int64(len(data)) != want.Size {
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != want.SHA256 {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return false
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return false
		}
		return true
	}
	return false
}

func downloadAsset(ctx context.Context, server, version, rel string, want staticManifestFile, dest string) error {
	target, err := assetURLFor(server, rel, version)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return fmt.Errorf("下载 %s 失败：网络错误", rel)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 %s 失败：HTTP %d", rel, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, want.Size+1))
	if err != nil {
		return fmt.Errorf("下载 %s 失败：%v", rel, err)
	}
	if int64(len(data)) != want.Size {
		return fmt.Errorf("下载 %s 大小不符", rel)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != want.SHA256 {
		return fmt.Errorf("下载 %s 校验和不匹配", rel)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600)
}

func syncStaticAssets(ctx context.Context, server string) error {
	base, err := assetCacheBaseDir()
	if err != nil {
		return err
	}
	return syncStaticAssetsIn(ctx, server, base)
}

// syncStaticAssetsIn 从站点版本接口与静态资源清单增量同步到本地版本目录。
// 已存在的同版本同摘要目录直接复用；文件优先生效：本地已有同哈希文件直接复制，缺失/变更才下载。
func syncStaticAssetsIn(ctx context.Context, server, baseDir string) error {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" {
		return errors.New("缺少站点地址")
	}
	info, err := fetchServerVersion(ctx, server)
	if err != nil {
		return err
	}
	if strings.TrimSpace(info.StaticVersion) == "" || strings.TrimSpace(info.StaticDigest) == "" {
		return nil
	}
	version := strings.TrimSpace(info.StaticVersion)
	digest := strings.TrimSpace(info.StaticDigest)
	if !validBundleVersion(version) || !validHexSHA256(digest) {
		return errors.New("站点返回的静态资源版本无效")
	}
	if dir, ok := findCachedBundle(baseDir, version, digest); ok {
		registerAssetRoot(version, dir, true)
		return nil
	}
	m, raw, err := fetchStaticManifest(ctx, server, info.StaticManifest)
	if err != nil {
		return err
	}
	if m.Version != version || m.Digest != digest {
		return errors.New("静态资源清单与版本接口不一致")
	}

	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return err
	}
	target := filepath.Join(baseDir, bundleDirName(version, digest))
	tmp, err := os.MkdirTemp(baseDir, ".tmp-assets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	candidates := registeredAssetRoots()
	names := make([]string, 0, len(m.Files))
	for name := range m.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, rel := range names {
		want := m.Files[rel]
		dest := filepath.Join(tmp, filepath.FromSlash(rel))
		if copyLocalAssetIfMatching(candidates, rel, want, dest) {
			continue
		}
		if err := downloadAsset(ctx, server, version, rel, want, dest); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, ".manifest.json"), raw, 0o600); err != nil {
		return err
	}
	meta, err := json.Marshal(assetCacheMeta{Version: version, Digest: digest})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, ".ready"), meta, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		if dir, ok := findCachedBundle(baseDir, version, digest); ok {
			registerAssetRoot(version, dir, true)
			return nil
		}
		return err
	}
	registerAssetRoot(version, target, true)
	return nil
}

// staticAssetSyncer 在启动、站点切换和失败重试窗口后触发同步，不阻塞窗口与通知轮询。
type staticAssetSyncer struct {
	manager   *profileManager
	stopCh    chan struct{}
	doneCh    chan struct{}
	mu        sync.Mutex
	server    string
	inFlight  bool
	nextCheck time.Time
}

func startStaticAssetSyncer(manager *profileManager) *staticAssetSyncer {
	s := &staticAssetSyncer{
		manager: manager,
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	go s.run()
	return s
}

func (s *staticAssetSyncer) Stop() {
	select {
	case <-s.stopCh:
		return
	default:
		close(s.stopCh)
	}
	<-s.doneCh
}

func (s *staticAssetSyncer) run() {
	defer close(s.doneCh)
	s.maybeSync()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.maybeSync()
		}
	}
}

func (s *staticAssetSyncer) maybeSync() {
	key, _ := s.manager.Active()
	if key == nil {
		return
	}
	server := strings.TrimRight(strings.TrimSpace(key.Server), "/")
	if server == "" {
		return
	}
	s.mu.Lock()
	if server != s.server {
		s.server = server
		s.nextCheck = time.Time{}
	}
	if s.inFlight || time.Now().Before(s.nextCheck) {
		s.mu.Unlock()
		return
	}
	s.inFlight = true
	s.mu.Unlock()

	go func(server string) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		err := syncStaticAssets(ctx, server)
		s.mu.Lock()
		s.inFlight = false
		if err != nil {
			s.nextCheck = time.Now().Add(staticSyncRetry)
		} else {
			s.nextCheck = time.Now().Add(staticSyncInterval)
		}
		s.mu.Unlock()
	}(server)
}
