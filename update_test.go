package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-state.json")
	if got := readUpdateState(path); got != (updateNoticeState{}) {
		t.Fatalf("missing state = %+v", got)
	}
	want := updateNoticeState{Server: "https://box.example.com", Version: "1.2.0", Kind: "update"}
	if err := writeUpdateState(path, want); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := readUpdateState(path); got != want {
		t.Fatalf("state = %+v, want %+v", got, want)
	}
}

func TestSafeDownloadURL(t *testing.T) {
	if got := safeDownloadURL(" https://box.example.com/dl.exe "); got != "https://box.example.com/dl.exe" {
		t.Fatalf("valid url = %q", got)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "file:///C:/x.exe", "mailto:a@b.c", "ftp://x/y", "https://"} {
		if got := safeDownloadURL(bad); got != "" {
			t.Errorf("safeDownloadURL(%q) = %q, want empty", bad, got)
		}
	}
}

func TestFormatUpdateNotice(t *testing.T) {
	st := &clientVersionStatus{
		Current: "1.0.0", Latest: "1.2.0", DownloadURL: "https://box.example.com/dl",
		UpdateAvailable: true,
	}
	title, msg, target := formatUpdateNotice(st)
	if title != "狼的提问箱：发现新版本" || !strings.Contains(msg, "1.2.0") || !strings.Contains(msg, "1.0.0") ||
		!strings.Contains(msg, "点击此通知立即下载更新") || target != "https://box.example.com/dl" {
		t.Fatalf("available notice = %q, %q, %q", title, msg, target)
	}

	st = &clientVersionStatus{Current: "0.9.0", Latest: "1.2.0", Min: "1.1.0", Unsupported: true}
	title, msg, target = formatUpdateNotice(st)
	if title != "狼的提问箱：需要更新" || !strings.Contains(msg, "不再受支持") ||
		!strings.Contains(msg, "联系站点管理员") || strings.Contains(msg, "点击此通知") || target != "" {
		t.Fatalf("unsupported notice = %q, %q, %q", title, msg, target)
	}

	st = &clientVersionStatus{Current: "0.9.0", Min: "1.0.0", DownloadURL: "javascript:alert(1)", Unsupported: true}
	_, msg, target = formatUpdateNotice(st)
	if target != "" || strings.Contains(msg, "javascript") {
		t.Fatalf("bad download url must be ignored: msg=%q target=%q", msg, target)
	}
}

func TestUpdateNoticeKindAndVersion(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	if got := updateNoticeKind(&clientVersionStatus{Current: "1.0.0", Latest: "1.0.0"}); got != "" {
		t.Fatalf("up-to-date kind = %q", got)
	}
	if got := updateNoticeKind(&clientVersionStatus{Current: "1.0.0", Latest: "1.1.0", UpdateAvailable: true}); got != "update" {
		t.Fatalf("update kind = %q", got)
	}
	if got := updateNoticeKind(&clientVersionStatus{Current: "1.0.0", Min: "1.1.0", Unsupported: true}); got != "unsupported" {
		t.Fatalf("unsupported kind = %q", got)
	}
	if got := updateNoticeVersion(&clientVersionStatus{Latest: "1.2.0", Min: "1.1.0"}); got != "1.2.0" {
		t.Fatalf("version = %q", got)
	}
	if got := updateNoticeVersion(&clientVersionStatus{Min: "1.1.0"}); got != "1.1.0" {
		t.Fatalf("fallback version = %q", got)
	}
}

func TestFetchActiveVersionStatus(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	ghFailed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ghFailed.Close()
	oldReleaseURL := githubLatestReleaseURL
	githubLatestReleaseURL = ghFailed.URL
	t.Cleanup(func() { githubLatestReleaseURL = oldReleaseURL })

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"latest_version": "1.2.0",
			"min_version":    "1.1.0",
			"download_url":   "https://box.example.com/dl",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "client.key")
	manager := newProfileManager(path)
	if _, err := fetchActiveVersionStatus(context.Background(), manager); err == nil {
		t.Fatal("GitHub 不可达且无站点时应返回错误")
	}
	if err := manager.AddProfile(&keyFile{Version: clientKeyVersion, Server: srv.URL, Token: "tok"}); err != nil {
		t.Fatalf("AddProfile: %v", err)
	}
	st, err := fetchActiveVersionStatus(context.Background(), manager)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !st.UpdateAvailable || !st.Unsupported || st.DownloadURL != "https://box.example.com/dl" {
		t.Fatalf("status = %+v", st)
	}

	srv.Close()
	if _, err := fetchActiveVersionStatus(context.Background(), manager); err == nil {
		t.Fatal("站点不可达时应返回错误")
	}
}
