package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestParseKeyFile(t *testing.T) {
	valid := `{"version":1,"server":"https://box.example.com/","token":" tb_ok ","device":"pc"}`
	k, err := parseKeyFile([]byte(valid))
	if err != nil {
		t.Fatalf("parse valid: %v", err)
	}
	if k.Server != "https://box.example.com" || k.Token != "tb_ok" {
		t.Fatalf("unexpected parsed key: %+v", k)
	}
	if k, err := parseKeyFile(append([]byte{0xEF, 0xBB, 0xBF}, []byte(valid)...)); err != nil || k.Token != "tb_ok" {
		t.Fatalf("BOM file should parse: %v", err)
	}
	// 本机回环允许 http（本地联调）；非回环必须 https。
	if k, err := parseKeyFile([]byte(`{"version":1,"server":"http://127.0.0.1:5877/","token":"tbk_ok"}`)); err != nil || k.Server != "http://127.0.0.1:5877" {
		t.Fatalf("loopback http should parse: %v %+v", err, k)
	}
	for _, bad := range []string{
		`not json`,
		`{"version":2,"server":"https://a","token":"x"}`,
		`{"version":1,"server":"ftp://a","token":"x"}`,
		`{"version":1,"server":"http://box.example.com","token":"x"}`,
		`{"version":1,"server":"https://user:pass@a","token":"x"}`,
		`{"version":1,"server":"https://a/?q=1","token":"x"}`,
		`{"version":1,"server":"https://a/#frag","token":"x"}`,
		`{"version":1,"server":"https://a","token":""}`,
		`{"version":1,"server":"https://a","token":"x","target":"//evil"}`,
	} {
		if _, err := parseKeyFile([]byte(bad)); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestRenderBootstrapHTML(t *testing.T) {
	key := &keyFile{
		Version: 1,
		Server:  "https://box.example.com",
		Token:   `tbk_abc"<>&`,
		Target:  "/user/profile",
	}
	recoverURL := "http://127.0.0.1:12345/reset-key/0123456789abcdef0123456789abcdef"
	page, err := renderBootstrapHTML(key, recoverURL)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{
		`action="https://box.example.com/api/v1/client/session"`,
		`name="token" value="tbk_abc&#34;&lt;&gt;&amp;"`,
		`name="to" value="/user/profile"`,
		`name="recover" value="http://127.0.0.1:12345/reset-key/0123456789abcdef0123456789abcdef"`,
		`/api/probe`,
		`id="retry"`,
		`<code>https://box.example.com</code>`,
		`<title>狼的提问箱</title>`,
		`正在连接狼的提问箱…`,
		`data:image/png;base64,`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("页面缺少 %q", want)
		}
	}
}

func TestRenderImportHTMLDefaultsAndWrapping(t *testing.T) {
	page, err := renderImportHTML("", false)
	if err != nil {
		t.Fatalf("render import: %v", err)
	}
	for _, want := range []string{
		`id="scan-server"`,
		`value="https://box.shiroko.one"`,
		`#scan-box p{overflow-wrap:anywhere;word-break:break-all}`,
		`#scan-url{word-break:break-all}`,
		`请使用已登录过提问箱的手机浏览器扫描二维码`,
		`立即下载更新`,
		`/api/update/start`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("导入页缺少 %q", want)
		}
	}
}

func TestLocalServerResetClearsStaleKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	key := &keyFile{Version: 1, Server: "https://box.example.com", Token: "tbk_old"}
	if err := saveKeyFile(keyPath, key); err != nil {
		t.Fatalf("save key: %v", err)
	}
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`name="recover" value="([^"]+)"`).FindSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("引导页缺少 recover 地址: %s", body)
	}
	recoverURL := string(m[1])
	origin := strings.TrimSuffix(url, "/")
	if !strings.HasPrefix(recoverURL, origin+"/reset-key/") {
		t.Fatalf("recover 地址不应指向别的来源: %s", recoverURL)
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	wrongURL := origin + "/reset-key/" + strings.Repeat("0", 32)
	resp, err = noRedirect.Get(wrongURL)
	if err != nil {
		t.Fatalf("GET wrong reset: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("错误 nonce 状态 = %d, want 404", resp.StatusCode)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("错误 nonce 不应删除密钥文件: %v", err)
	}

	resp, err = noRedirect.Get(recoverURL)
	if err != nil {
		t.Fatalf("GET recover: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("reset 响应 = %d Location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("reset 后密钥文件应已删除, stat err=%v", err)
	}

	resp, err = http.Get(url)
	if err != nil {
		t.Fatalf("GET / after reset: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "选择密钥文件") || !strings.Contains(string(body), "客户端密钥已在后台失效或撤销") {
		t.Fatalf("reset 后应显示重新导入页面及提示: %s", body)
	}
}

func TestLocalServerImportThenBootstrap(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "选择密钥文件") || !strings.Contains(string(body), "还没有导入客户端密钥") || !strings.Contains(string(body), "导入狼的提问箱客户端密钥") {
		t.Fatalf("首次启动应显示导入页面: %s", body)
	}

	keyJSON := `{"version":1,"server":"https://box.example.com","token":"tbk_test","device":"我的电脑"}`
	request, _ := http.NewRequest(http.MethodPost, url+"api/import", strings.NewReader(keyJSON))
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Origin", "http://evil.example")
	evilResp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("cross-origin import request: %v", err)
	}
	evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin import status = %d, want 403", evilResp.StatusCode)
	}

	request, _ = http.NewRequest(http.MethodPost, url+"api/import", strings.NewReader(keyJSON))
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Origin", strings.TrimRight(url, "/"))
	resp, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /api/import: %v", err)
	}
	var result struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !result.OK {
		t.Fatalf("import failed: status=%d body=%+v", resp.StatusCode, result)
	}

	saved, err := loadKeyFile(keyPath)
	if err != nil {
		t.Fatalf("load saved key: %v", err)
	}
	if saved.Token != "tbk_test" || saved.Server != "https://box.example.com" {
		t.Fatalf("saved key mismatch: %+v", saved)
	}

	resp, err = http.Get(url)
	if err != nil {
		t.Fatalf("GET / after import: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `action="https://box.example.com/api/v1/client/session"`) {
		t.Fatalf("导入后应显示自动登录引导页: %s", body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}

	// 下一次启动直接读取本地文件进入引导页，不再出现导入界面。
	url2, stop2, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("restart local server: %v", err)
	}
	defer stop2()
	resp, err = http.Get(url2)
	if err != nil {
		t.Fatalf("GET / restarted: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "tbk_test") || strings.Contains(string(body), "选择密钥文件") {
		t.Fatalf("重启后应直接自动登录: %s", body)
	}
}

// DNS rebinding：攻击者域名解析到 127.0.0.1 后，Host 仍是攻击者域名。
// 本地服务必须校验 Host 只能是 127.0.0.1/localhost + 实际端口，
// 否则可读取引导页里的长期密钥或覆盖本地 key 文件。
func TestLocalServerRejectsRebindHost(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	key := &keyFile{Version: 1, Server: "https://box.example.com", Token: "tbk_secret"}
	if err := saveKeyFile(keyPath, key); err != nil {
		t.Fatalf("save key: %v", err)
	}
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()

	origin := strings.TrimRight(url, "/")
	reboundHost := strings.TrimPrefix(origin, "http://")
	if i := strings.LastIndex(reboundHost, ":"); i > 0 {
		reboundHost = "evil.example" + reboundHost[i:]
	}

	// 1) 伪造 Host 读取引导页：必须 403 且不泄露 token。
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Host = reboundHost
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("rebind GET status = %d, want 403", resp.StatusCode)
	}
	if strings.Contains(string(body), "tbk_secret") {
		t.Fatalf("rebind GET leaked token: %s", body)
	}

	// 2) 伪造 Host+Origin 覆盖密钥：必须 403 且本地文件不被改动。
	evilKey := `{"version":1,"server":"https://attacker.example","token":"tbk_attacker"}`
	req, _ = http.NewRequest(http.MethodPost, origin+"/api/import", strings.NewReader(evilKey))
	req.Host = reboundHost
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "http://"+reboundHost)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/import: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("rebind import status = %d, want 403", resp.StatusCode)
	}
	saved, err := loadKeyFile(keyPath)
	if err != nil {
		t.Fatalf("load saved key: %v", err)
	}
	if saved.Token != "tbk_secret" || saved.Server != "https://box.example.com" {
		t.Fatalf("rebind import modified local key: %+v", saved)
	}

	// 3) localhost + 实际端口同样被接受。
	req, _ = http.NewRequest(http.MethodGet, url, nil)
	req.Host = "localhost:" + reboundHost[strings.LastIndex(reboundHost, ":")+1:]
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET / localhost: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("localhost GET status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Fatalf("Referrer-Policy = %q, want strict-origin-when-cross-origin（no-referrer/same-origin 会让 WebView2 把跨域表单 Origin 变成 null，被站点拒绝）", got)
	}
}

// /api/probe 在提交密钥前探测站点可达性：成功返回 ok，失败返回 ok:false 与原因。
func TestLocalServerProbe(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	keyPath := filepath.Join(t.TempDir(), "client.key")
	if err := saveKeyFile(keyPath, &keyFile{Version: 1, Server: upstream.URL, Token: "tbk_test"}); err != nil {
		t.Fatalf("save key: %v", err)
	}
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()
	origin := strings.TrimRight(url, "/")

	probe := func() (int, string) {
		req, _ := http.NewRequest(http.MethodPost, origin+"/api/probe", nil)
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /api/probe: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(body)
	}

	code, body := probe()
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("reachable probe = %d %s, want 200 ok:true", code, body)
	}

	// 跨来源调用探测接口应被拒绝。
	req, _ := http.NewRequest(http.MethodPost, origin+"/api/probe", nil)
	req.Header.Set("Origin", "http://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin probe: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin probe status = %d, want 403", resp.StatusCode)
	}

	// 站点不可达：返回 ok:false 供引导页展示错误与重试。
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	if err := saveKeyFile(keyPath, &keyFile{Version: 1, Server: deadURL, Token: "tbk_test"}); err != nil {
		t.Fatalf("save dead key: %v", err)
	}
	url2, stop2, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start2: %v", err)
	}
	defer stop2()
	origin = strings.TrimRight(url2, "/")
	code, body = probe()
	if code != http.StatusBadGateway || !strings.Contains(body, `"ok":false`) {
		t.Fatalf("unreachable probe = %d %s, want 502 ok:false", code, body)
	}
}

func TestLocalServerRejectsBadImport(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "client.key")
	url, stop, err := startLocalServer(keyPath)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer stop()

	request, _ := http.NewRequest(http.MethodPost, url+"api/import", bytes.NewBufferString(`{"version":1,"server":"https://a"}`))
	request.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /api/import: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("invalid key must not be saved, stat err=%v", err)
	}
}
