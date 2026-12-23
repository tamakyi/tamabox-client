package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseKeyFile(t *testing.T) {
	valid := []byte(`{"version":1,"server":"https://box.example.com/","token":" tbk_a ","device":"PC"}`)
	k, err := parseKeyFile(valid)
	if err != nil {
		t.Fatalf("valid key: %v", err)
	}
	if k.Server != "https://box.example.com" || k.Token != "tbk_a" || k.Device != "PC" {
		t.Fatalf("parsed = %+v", k)
	}
	// 允许 UTF-8 BOM。
	if _, err := parseKeyFile(append([]byte{0xEF, 0xBB, 0xBF}, valid...)); err != nil {
		t.Fatalf("bom key: %v", err)
	}
	if _, err := parseKeyFile([]byte(`{"version":1,"server":"http://127.0.0.1:5877","token":"tbk_local"}`)); err != nil {
		t.Fatalf("loopback http should be allowed: %v", err)
	}
	bad := []string{
		`not json`,
		`{"version":2,"server":"https://a.example.com","token":"tbk_a"}`,
		`{"version":1,"server":"https://a.example.com"}`,
		`{"version":1,"server":"http://a.example.com","token":"tbk_a"}`,
		`{"version":1,"server":"ftp://a.example.com","token":"tbk_a"}`,
		`{"version":1,"server":"https://a.example.com","token":"tbk_a","target":"https://evil.example"}`,
		`{"version":1,"server":"https://a.example.com","token":"tbk_a","target":"//evil.example"}`,
	}
	for _, raw := range bad {
		if _, err := parseKeyFile([]byte(raw)); err == nil {
			t.Errorf("parseKeyFile(%q) should fail", raw)
		}
	}
}

func TestValidateServerURL(t *testing.T) {
	for _, ok := range []string{"https://box.example.com", "https://box.example.com/", "http://127.0.0.1:8080", "http://localhost:3000", "http://[::1]:8080"} {
		if _, err := validateServerURL(ok); err != nil {
			t.Errorf("validateServerURL(%q) unexpected err: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "box.example.com", "http://box.example.com", "https://user:pass@box.example.com", "https://box.example.com/?a=1", "javascript:alert(1)"} {
		if _, err := validateServerURL(bad); err == nil {
			t.Errorf("validateServerURL(%q) should fail", bad)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"v1.2.0", "1.1.9", 1},
		{"1.10.0", "1.9.9", 1},
		{"2.0", "2.0.0", 0},
		{"1.0.0-beta", "1.0.0", 0},
		{"", "1.0.0", -1},
		{"3.0.1", "3.0", 1},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%q,%q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestBuildVersionStatus(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	st := buildVersionStatus(&serverVersionInfo{LatestVersion: "1.2.0", MinVersion: "1.1.0", DownloadURL: "https://box.example.com/dl"})
	if !st.UpdateAvailable || !st.Unsupported || st.DownloadURL == "" {
		t.Fatalf("status = %+v", st)
	}
	st = buildVersionStatus(&serverVersionInfo{LatestVersion: "1.0.0"})
	if st.UpdateAvailable || st.Unsupported {
		t.Fatalf("up to date status = %+v", st)
	}
	if !isVersionNewer("2.0.0", "1.9.9") || isVersionNewer("1.0.0", "1.0.0") {
		t.Fatal("isVersionNewer mismatch")
	}
}

func TestValidateExternalURL(t *testing.T) {
	for _, ok := range []string{"https://box.example.com/a?b=1", "http://127.0.0.1:5877/", "mailto:user@example.com"} {
		if _, err := validateExternalURL(ok); err != nil {
			t.Errorf("validateExternalURL(%q) unexpected err: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "file:///C:/windows/win.ini", "javascript:alert(1)", "ftp://example.com", "https://", "mailto:"} {
		if _, err := validateExternalURL(bad); err == nil {
			t.Errorf("validateExternalURL(%q) should fail", bad)
		}
	}
}

func TestWindowSizePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "window.json")
	if w, h := loadWindowSize(path); w != defaultWindowW || h != defaultWindowH {
		t.Fatalf("missing config = %dx%d", w, h)
	}
	if err := saveWindowSize(path, 1400, 900); err != nil {
		t.Fatalf("save: %v", err)
	}
	if w, h := loadWindowSize(path); w != 1400 || h != 900 {
		t.Fatalf("loaded = %dx%d", w, h)
	}
	if w, h := clampWindowSize(10, 10); w != 640 || h != 480 {
		t.Fatalf("clamp min = %dx%d", w, h)
	}
	if w, h := clampWindowSize(99999, 99999); w != 4096 || h != 3072 {
		t.Fatalf("clamp max = %dx%d", w, h)
	}
	if err := saveWindowSize(path, 0, 0); err != nil {
		t.Fatalf("save default: %v", err)
	}
}

func TestScanStartPollAndServerVersion(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	var pollCount int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/client/scan/start":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code":       "tbs_scan_code",
				"url":        "https://upstream.example/client/scan/tbs_scan_code",
				"qr_png":     base64.StdEncoding.EncodeToString([]byte("fake-png")),
				"expires_in": 180,
			})
		case "/api/v1/client/scan/tbs_scan_code":
			if atomic.AddInt32(&pollCount, 1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status": "approved",
				"key": map[string]interface{}{
					"version": 1,
					"server":  "http://" + r.Host,
					"token":   "tbk_from_scan",
					"device":  "扫码设备",
				},
			})
		case "/api/v1/client/version":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"latest_version": "9.9.9",
				"min_version":    "1.0.0",
				"download_url":   "https://upstream.example/download",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	ctx := context.Background()
	start, err := startScan(ctx, upstream.URL, "扫码设备")
	if err != nil {
		t.Fatalf("startScan: %v", err)
	}
	if start.Code != "tbs_scan_code" || start.URL == "" || start.QRPng == "" || start.ExpiresIn != 180 {
		t.Fatalf("start = %+v", start)
	}
	status, key, err := pollScan(ctx, upstream.URL, start.Code)
	if err != nil || status != "pending" || key != nil {
		t.Fatalf("first poll: status=%q key=%+v err=%v", status, key, err)
	}
	status, key, err = pollScan(ctx, upstream.URL, start.Code)
	if err != nil || status != "approved" || key == nil || key.Token != "tbk_from_scan" || key.Device != "扫码设备" {
		t.Fatalf("second poll: status=%q key=%+v err=%v", status, key, err)
	}

	info, err := fetchServerVersion(ctx, upstream.URL)
	if err != nil {
		t.Fatalf("fetchServerVersion: %v", err)
	}
	if info.LatestVersion != "9.9.9" || info.MinVersion != "1.0.0" || info.DownloadURL != "https://upstream.example/download" {
		t.Fatalf("version info = %+v", info)
	}
	st := buildVersionStatus(info)
	if !st.UpdateAvailable || st.Unsupported {
		t.Fatalf("version status = %+v", st)
	}

	// 保存扫码密钥并确保可以持久化到 profile store。
	path := filepath.Join(t.TempDir(), "client.key")
	mgr := newProfileManager(path)
	key.Server = strings.TrimRight(key.Server, "/")
	if err := mgr.AddProfile(key); err != nil {
		t.Fatalf("add scan profile: %v", err)
	}
	if active, _ := mgr.Active(); active == nil || active.Token != "tbk_from_scan" {
		t.Fatalf("active = %+v", active)
	}
}
