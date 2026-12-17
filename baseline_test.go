package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func resetLocalAssetState(t *testing.T) {
	t.Helper()
	assetRootsMu.Lock()
	assetRoots = map[string][]string{}
	assetRootsMu.Unlock()
	t.Cleanup(func() {
		assetRootsMu.Lock()
		assetRoots = map[string][]string{}
		assetRootsMu.Unlock()
	})
}

func TestPrepareBaselineAssetsAndResolve(t *testing.T) {
	resetLocalAssetState(t)
	base := t.TempDir()
	if err := prepareBaselineAssetsIn(base); err != nil {
		t.Fatalf("prepareBaselineAssetsIn: %v", err)
	}

	target := filepath.Join(base, baselineVersion)
	if _, err := os.Stat(filepath.Join(target, ".ready")); err != nil {
		t.Fatalf("标记文件缺失: %v", err)
	}
	for _, rel := range []string{"css/base.css", "js/global.js", "favicon.ico"} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err != nil {
			t.Errorf("基线资源 %s 未展开: %v", rel, err)
		}
	}
	original, err := fs.ReadFile(baselineStaticFS, "css/base.css")
	if err != nil {
		t.Fatal(err)
	}
	extracted, err := os.ReadFile(filepath.Join(target, "css", "base.css"))
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != string(extracted) {
		t.Fatal("展开后的 base.css 与内置内容不一致")
	}

	// 再次调用应直接复用版本目录，不报错也不改写已存在文件。
	if err := prepareBaselineAssetsIn(base); err != nil {
		t.Fatalf("second prepareBaselineAssetsIn: %v", err)
	}

	uri := "https://box.example.org/static/css/base.css?v=" + baselineVersion
	got, ok := resolveLocalAsset(uri)
	if !ok || got != filepath.Join(target, "css", "base.css") {
		t.Fatalf("resolveLocalAsset(%q) = %q, %v", uri, got, ok)
	}

	reject := []string{
		"https://box.example.org/static/css/base.css?v=old-version",
		"https://box.example.org/static/css/base.css",
		"https://box.example.org/static/../version.txt?v=" + baselineVersion,
		"https://box.example.org/static/css/%2e%2e/version.txt?v=" + baselineVersion,
		"https://box.example.org/static/nope.css?v=" + baselineVersion,
		"https://box.example.org/other/css/base.css?v=" + baselineVersion,
		"file:///etc/passwd?/static/css/base.css&v=" + baselineVersion,
		"https://box.example.org/static/.ready?v=" + baselineVersion,
	}
	for _, raw := range reject {
		if path, ok := resolveLocalAsset(raw); ok {
			t.Errorf("resolveLocalAsset(%q) 应拒绝，却返回 %q", raw, path)
		}
	}
}
