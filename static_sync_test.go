package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

type fakeAssetServer struct {
	mu               sync.Mutex
	version          string
	files            map[string][]byte
	corrupt          map[string][]byte
	manifest         []byte
	digest           string
	versionRequests  int
	manifestRequests int
	assetRequests    map[string]int
	server           *httptest.Server
}

func newFakeAssetServer(t *testing.T, version string, files map[string][]byte, corrupt map[string][]byte) *fakeAssetServer {
	t.Helper()
	f := &fakeAssetServer{version: version, files: files, corrupt: corrupt, assetRequests: map[string]int{}}
	f.setFiles(version, files)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/client/version":
			f.versionRequests++
			_ = json.NewEncoder(w).Encode(map[string]string{
				"latest_version":  "1.0.0",
				"min_version":     "",
				"download_url":    "",
				"static_version":  f.version,
				"static_digest":   f.digest,
				"static_manifest": "/static/manifest.json",
			})
		case r.URL.Path == "/static/manifest.json":
			f.manifestRequests++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(f.manifest)
		case strings.HasPrefix(r.URL.Path, "/static/"):
			rel := strings.TrimPrefix(r.URL.Path, "/static/")
			if r.URL.Query().Get("v") != f.version {
				http.NotFound(w, r)
				return
			}
			f.assetRequests[rel]++
			if bad, ok := f.corrupt[rel]; ok {
				_, _ = w.Write(bad)
				return
			}
			data, ok := f.files[rel]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAssetServer) setFiles(version string, files map[string][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version = version
	f.files = files
	entries := make(map[string]staticManifestFile, len(files))
	for rel, data := range files {
		sum := sha256.Sum256(data)
		entries[rel] = staticManifestFile{Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	}
	m := staticManifest{
		Version: version,
		Digest:  computeStaticManifestDigest(entries),
		Files:   entries,
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	f.digest = m.Digest
	f.manifest = raw
}

func (f *fakeAssetServer) counts() (versions, manifests int, assets map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	assets = make(map[string]int, len(f.assetRequests))
	for k, v := range f.assetRequests {
		assets[k] = v
	}
	return f.versionRequests, f.manifestRequests, assets
}

func TestSyncStaticAssetsIncremental(t *testing.T) {
	resetLocalAssetState(t)
	base := t.TempDir()
	if err := prepareBaselineAssetsIn(base); err != nil {
		t.Fatalf("prepare baseline: %v", err)
	}
	baseCSS, err := fs.ReadFile(baselineStaticFS, "css/base.css")
	if err != nil {
		t.Fatal(err)
	}

	filesV1 := map[string][]byte{
		"css/base.css":        baseCSS,
		"css/pages/extra.css": []byte(".extra{color:red}"),
	}
	f := newFakeAssetServer(t, "vtest1", filesV1, nil)
	ctx := context.Background()

	if err := syncStaticAssetsIn(ctx, f.server.URL, base); err != nil {
		t.Fatalf("sync v1: %v", err)
	}
	versions, manifests, assets := f.counts()
	if versions != 1 || manifests != 1 {
		t.Fatalf("v1 counts versions=%d manifests=%d", versions, manifests)
	}
	if assets["css/pages/extra.css"] != 1 {
		t.Fatalf("v1 新文件应下载一次: %+v", assets)
	}
	if _, downloaded := assets["css/base.css"]; downloaded {
		t.Fatalf("命中内置基线哈希的文件不应再下载: %+v", assets)
	}

	path, ok := resolveLocalAsset(f.server.URL + "/static/css/pages/extra.css?v=vtest1")
	if !ok {
		t.Fatal("同步后应命中本地 extra.css")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != ".extra{color:red}" {
		t.Fatalf("本地 extra.css 内容异常: %q err=%v", data, err)
	}
	if path, ok := resolveLocalAsset(f.server.URL + "/static/css/base.css?v=vtest1"); !ok || !strings.Contains(path, base) {
		t.Fatalf("base.css 应命中本地: %q %v", path, ok)
	}

	// 同版本同摘要再次同步：只请求版本接口，不再拉清单或文件。
	if err := syncStaticAssetsIn(ctx, f.server.URL, base); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	versions, manifests, assets = f.counts()
	if versions != 2 || manifests != 1 || assets["css/pages/extra.css"] != 1 {
		t.Fatalf("重复同步不应重复下载: versions=%d manifests=%d assets=%+v", versions, manifests, assets)
	}

	// 版本更新：base.css 仍可由内置基线复用，只下载变化与新增加的文件。
	filesV2 := map[string][]byte{
		"css/base.css":        baseCSS,
		"css/pages/extra.css": []byte(".extra{color:blue}"),
		"js/new.js":           []byte("window.newAsset=1"),
	}
	f.setFiles("vtest2", filesV2)
	if err := syncStaticAssetsIn(ctx, f.server.URL, base); err != nil {
		t.Fatalf("sync v2: %v", err)
	}
	_, manifests, assets = f.counts()
	if manifests != 2 || assets["css/pages/extra.css"] != 2 || assets["js/new.js"] != 1 {
		t.Fatalf("v2 应只下载变化文件: manifests=%d assets=%+v", manifests, assets)
	}
	if n := assets["css/base.css"]; n != 0 {
		t.Fatalf("v2 未变化的 base.css 不应下载: %d", n)
	}

	// 旧版本目录保留，仍可命中；新版本命中新内容。
	if path, ok := resolveLocalAsset("https://box.example.org/static/css/pages/extra.css?v=vtest1"); !ok {
		t.Fatal("旧版本缓存应保留")
	} else if data, _ := os.ReadFile(path); string(data) != ".extra{color:red}" {
		t.Fatalf("旧版本内容被覆盖: %q", data)
	}
	path, ok = resolveLocalAsset("https://box.example.org/static/js/new.js?v=vtest2")
	if !ok {
		t.Fatal("v2 应命中本地新文件")
	}
	if data, _ := os.ReadFile(path); string(data) != "window.newAsset=1" {
		t.Fatalf("v2 新文件内容异常: %q", data)
	}

	// 模拟重启离线：清空内存注册表后扫描磁盘目录应恢复两个版本。
	assetRootsMu.Lock()
	assetRoots = map[string][]string{}
	assetRootsMu.Unlock()
	loadCachedAssetBundles(base)
	if _, ok := resolveLocalAsset("https://box.example.org/static/css/pages/extra.css?v=vtest1"); !ok {
		t.Fatal("重启扫描后旧版本应恢复注册")
	}
	if _, ok := resolveLocalAsset("https://box.example.org/static/js/new.js?v=vtest2"); !ok {
		t.Fatal("重启扫描后新版本应恢复注册")
	}
}

func TestSyncStaticAssetsRejectsBadChecksum(t *testing.T) {
	resetLocalAssetState(t)
	base := t.TempDir()
	if err := prepareBaselineAssetsIn(base); err != nil {
		t.Fatalf("prepare baseline: %v", err)
	}
	files := map[string][]byte{"js/bad.js": []byte("good-content")}
	f := newFakeAssetServer(t, "vbad1", files, map[string][]byte{"js/bad.js": []byte("evil-content")})
	if err := syncStaticAssetsIn(context.Background(), f.server.URL, base); err == nil {
		t.Fatal("校验和不匹配应导致同步失败")
	}
	if _, ok := resolveLocalAsset(f.server.URL + "/static/js/bad.js?v=vbad1"); ok {
		t.Fatal("失败的同步不应注册本地资源")
	}
	entries, _ := os.ReadDir(base)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "vbad1-") {
			t.Fatalf("失败的同步不应留下版本目录: %s", e.Name())
		}
	}
}

func TestValidateStaticManifest(t *testing.T) {
	good := func() *staticManifest {
		files := map[string]staticManifestFile{
			"css/a.css": {Size: 3, SHA256: strings.Repeat("a", 64)},
		}
		return &staticManifest{Version: "v1", Digest: computeStaticManifestDigest(files), Files: files}
	}
	if err := validateStaticManifest(good()); err != nil {
		t.Fatalf("合法清单被拒: %v", err)
	}
	cases := []struct {
		name string
		edit func(*staticManifest)
	}{
		{"版本号非法", func(m *staticManifest) { m.Version = "../v1" }},
		{"摘要非法", func(m *staticManifest) { m.Digest = "xyz" }},
		{"摘要不匹配", func(m *staticManifest) { m.Digest = strings.Repeat("0", 64) }},
		{"空清单", func(m *staticManifest) { m.Files = map[string]staticManifestFile{} }},
		{"路径穿越", func(m *staticManifest) {
			m.Files["../escape"] = staticManifestFile{Size: 1, SHA256: strings.Repeat("b", 64)}
			m.Digest = computeStaticManifestDigest(m.Files)
		}},
		{"隐藏文件", func(m *staticManifest) {
			m.Files[".ready"] = staticManifestFile{Size: 1, SHA256: strings.Repeat("b", 64)}
			m.Digest = computeStaticManifestDigest(m.Files)
		}},
		{"哈希大写", func(m *staticManifest) {
			m.Files["css/a.css"] = staticManifestFile{Size: 3, SHA256: strings.Repeat("A", 64)}
			m.Digest = computeStaticManifestDigest(m.Files)
		}},
		{"单文件超限", func(m *staticManifest) {
			m.Files["big.bin"] = staticManifestFile{Size: staticMaxFileSize + 1, SHA256: strings.Repeat("b", 64)}
			m.Digest = computeStaticManifestDigest(m.Files)
		}},
	}
	for _, tc := range cases {
		m := good()
		tc.edit(m)
		if err := validateStaticManifest(m); err == nil {
			t.Errorf("%s: 应被拒绝", tc.name)
		}
	}
}
