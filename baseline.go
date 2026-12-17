package main

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// 静态资源本地镜像：
//   - baseline/ 随客户端发布，提供最低限度的离线/首屏兜底；
//   - 运行时从站点清单增量同步到版本目录，更新后自动替换优先根目录。
//
// 请求的 ?v= 能匹配到本地根目录且文件存在时由本地直接返回，否则由 WebView 回源。
//
//go:embed all:baseline
var baselineBundle embed.FS

var (
	baselineVersion  string
	baselineStaticFS fs.FS

	assetRootsMu sync.RWMutex
	assetRoots   = map[string][]string{}
)

func init() {
	sub, err := fs.Sub(baselineBundle, "baseline/static")
	if err != nil {
		panic(err)
	}
	raw, err := baselineBundle.ReadFile("baseline/version.txt")
	if err != nil {
		panic(err)
	}
	version := strings.TrimSpace(string(raw))
	if version == "" || !validBundleVersion(version) {
		panic("baseline/version.txt 不是有效的版本号")
	}
	baselineStaticFS = sub
	baselineVersion = version
}

func assetCacheBaseDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return "", errors.New("无法获取本地缓存目录")
	}
	return filepath.Join(dir, "TamaBox", "static"), nil
}

func prepareBaselineAssets() error {
	base, err := assetCacheBaseDir()
	if err != nil {
		return err
	}
	return prepareBaselineAssetsIn(base)
}

// prepareBaselineAssetsIn 把内置基线资源展开到版本目录；目录已就绪时直接复用。
func prepareBaselineAssetsIn(baseDir string) error {
	target := filepath.Join(baseDir, baselineVersion)
	marker := filepath.Join(target, ".ready")
	if _, err := os.Stat(marker); err == nil {
		registerAssetRoot(baselineVersion, target, false)
		return nil
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(baseDir, ".baseline-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	err = fs.WalkDir(baselineStaticFS, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := filepath.FromSlash(p)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("非法基线资源路径：%s", p)
		}
		data, err := fs.ReadFile(baselineStaticFS, p)
		if err != nil {
			return err
		}
		dest := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o600)
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, ".ready"), []byte(baselineVersion), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		if _, statErr := os.Stat(marker); statErr == nil {
			registerAssetRoot(baselineVersion, target, false)
			return nil
		}
		return err
	}
	registerAssetRoot(baselineVersion, target, false)
	return nil
}

// loadCachedAssetBundles 启动时扫描已同步的版本目录并注册，保证离线时也能命中上次同步的缓存。
func loadCachedAssetBundles(baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(baseDir, entry.Name())
		meta, ok := readAssetCacheMeta(dir)
		if !ok {
			continue
		}
		if bundleDirName(meta.Version, meta.Digest) != entry.Name() {
			continue
		}
		registerAssetRoot(meta.Version, dir, true)
	}
}

func registerAssetRoot(version, root string, primary bool) {
	version = strings.TrimSpace(version)
	if version == "" || root == "" {
		return
	}
	clean := filepath.Clean(root)
	assetRootsMu.Lock()
	defer assetRootsMu.Unlock()
	old := assetRoots[version]
	next := make([]string, 0, len(old)+1)
	for _, r := range old {
		if r != clean {
			next = append(next, r)
		}
	}
	if primary {
		next = append([]string{clean}, next...)
	} else {
		next = append(next, clean)
	}
	assetRoots[version] = next
}

func registeredAssetRoots() []string {
	assetRootsMu.RLock()
	defer assetRootsMu.RUnlock()
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, roots := range assetRoots {
		for _, r := range roots {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

func validAssetRelPath(rel string) bool {
	if rel == "" || strings.Contains(rel, "\\") || !fs.ValidPath(rel) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// resolveLocalAsset 根据请求 URL 的 v 参数与 /static/ 路径在本地已注册目录中查找文件；
// 找不到或参数不合法返回 false，让 WebView 正常回源。
func resolveLocalAsset(rawURI string) (string, bool) {
	u, err := url.Parse(rawURI)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	version := u.Query().Get("v")
	if version == "" || !validBundleVersion(version) {
		return "", false
	}
	const prefix = "/static/"
	if !strings.HasPrefix(u.Path, prefix) {
		return "", false
	}
	rel := strings.TrimPrefix(u.Path, prefix)
	if !validAssetRelPath(rel) {
		return "", false
	}
	assetRootsMu.RLock()
	roots := append([]string(nil), assetRoots[version]...)
	assetRootsMu.RUnlock()
	for _, root := range roots {
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err == nil && info.Mode().IsRegular() {
			return full, true
		}
	}
	return "", false
}
