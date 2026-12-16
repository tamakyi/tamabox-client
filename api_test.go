package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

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

func doJSONRequest(t *testing.T, method, url, origin string, body interface{}, out interface{}) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestLocalServerScanProfilesAndVersion(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	var pollCount int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/client/scan/start":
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
		case r.URL.Path == "/api/v1/client/scan/tbs_scan_code":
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
		case r.URL.Path == "/api/v1/client/version":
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

	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start local server: %v", err)
	}
	defer stop()
	origin := strings.TrimRight(url, "/")

	// 跨来源发起扫码应被拒绝。
	var denied struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	code := doJSONRequest(t, http.MethodPost, origin+"/api/scan/start", "http://evil.example",
		map[string]string{"server": upstream.URL}, &denied)
	if code != http.StatusForbidden || denied.OK {
		t.Fatalf("cross-origin scan start = %d %+v", code, denied)
	}

	var start struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		QRPng string `json:"qr_png"`
	}
	code = doJSONRequest(t, http.MethodPost, origin+"/api/scan/start", origin,
		map[string]string{"server": upstream.URL, "device": "扫码设备"}, &start)
	if code != http.StatusOK || !start.OK || start.Code != "tbs_scan_code" || start.QRPng == "" {
		t.Fatalf("scan start = %d %+v", code, start)
	}

	var poll struct {
		OK     bool   `json:"ok"`
		Status string `json:"status"`
	}
	doJSONRequest(t, http.MethodPost, origin+"/api/scan/poll", origin, map[string]string{}, &poll)
	if poll.Status != "pending" {
		t.Fatalf("first poll = %+v", poll)
	}
	doJSONRequest(t, http.MethodPost, origin+"/api/scan/poll", origin, map[string]string{}, &poll)
	if poll.Status != "approved" {
		t.Fatalf("second poll = %+v", poll)
	}
	saved, err := loadKeyFile(keyPath)
	if err != nil || saved.Token != "tbk_from_scan" || saved.Server != upstream.URL {
		t.Fatalf("scan saved key = %+v err=%v", saved, err)
	}

	// 版本检查
	var ver struct {
		OK              bool   `json:"ok"`
		Current         string `json:"current"`
		Latest          string `json:"latest"`
		UpdateAvailable bool   `json:"update_available"`
		DownloadURL     string `json:"download_url"`
	}
	code = doJSONRequest(t, http.MethodPost, origin+"/api/version", origin, map[string]string{}, &ver)
	if code != http.StatusOK || !ver.OK || !ver.UpdateAvailable || ver.DownloadURL == "" || ver.Current != "1.0.0" {
		t.Fatalf("version check = %d %+v", code, ver)
	}

	// 再导入第二个站点，然后测试多站点切换与删除。
	second := `{"version":1,"server":"https://second.example.com","token":"tbk_second","device":"第二站点"}`
	req, _ := http.NewRequest(http.MethodPost, origin+"/api/import", strings.NewReader(second))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", origin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("import second: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import second status = %d", resp.StatusCode)
	}
	store, err := loadProfileStore(keyPath)
	if err != nil || len(store.Profiles) != 2 {
		t.Fatalf("store after import = %+v err=%v", store, err)
	}
	active, _ := loadKeyFile(keyPath)
	if active.Token != "tbk_second" {
		t.Fatalf("import should activate new profile: %+v", active)
	}
	var firstID string
	for _, p := range store.Profiles {
		if p.Token == "tbk_from_scan" {
			firstID = p.ID
		}
	}
	// 管理页应同时列出两个站点。
	resp, err = http.Get(origin + "/profiles")
	if err != nil {
		t.Fatalf("GET /profiles: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "第二站点") || !strings.Contains(string(body), upstream.URL) || !strings.Contains(string(body), "当前") {
		t.Fatalf("profiles page missing entries: %s", body)
	}
	// 切换站点
	var act struct {
		OK bool `json:"ok"`
	}
	doJSONRequest(t, http.MethodPost, origin+"/api/profiles/activate", origin, map[string]string{"id": firstID}, &act)
	if !act.OK {
		t.Fatalf("activate failed: %+v", act)
	}
	if k, err := loadKeyFile(keyPath); err != nil || k.Token != "tbk_from_scan" {
		t.Fatalf("active after switch = %+v err=%v", k, err)
	}
	// 删除当前站点，应切换到剩下的站点
	var del struct {
		OK    bool `json:"ok"`
		Empty bool `json:"empty"`
	}
	doJSONRequest(t, http.MethodPost, origin+"/api/profiles/delete", origin, map[string]string{"id": firstID}, &del)
	if !del.OK || del.Empty {
		t.Fatalf("delete active = %+v", del)
	}
	if k, err := loadKeyFile(keyPath); err != nil || k.Token != "tbk_second" {
		t.Fatalf("active after delete = %+v err=%v", k, err)
	}
	// 删除最后一个站点 -> 回到导入页
	var lastID string
	if st, _ := loadProfileStore(keyPath); len(st.Profiles) == 1 {
		lastID = st.Profiles[0].ID
	}
	doJSONRequest(t, http.MethodPost, origin+"/api/profiles/delete", origin, map[string]string{"id": lastID}, &del)
	if !del.OK || !del.Empty {
		t.Fatalf("delete last = %+v", del)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("删除最后一个站点后应移除密钥文件, stat err=%v", err)
	}
	resp, err = http.Get(url)
	if err != nil {
		t.Fatalf("GET / after delete all: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "选择密钥文件") || !strings.Contains(string(body), "扫码登录") {
		t.Fatalf("should show import page: %s", body)
	}
}
