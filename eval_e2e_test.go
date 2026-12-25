//go:build eval

package main

// 真实测试环境集成测试（Windows 客户端全功能验收）。
// 需要设置环境变量 EVAL_BASE 指向可访问的测试站点（例如 http://127.0.0.1:5893），
// 站点需配置 captcha_type = math、sse_enabled = true、可用的 S3 图片存储（可为本地假服务）。
// 运行方式：
//   EVAL_BASE=http://127.0.0.1:5893 EVAL_RESULTS=client_windows_results.json \
//     go test -tags eval -run TestEvalWindowsClient -v -count=1 -timeout 5m .
// 未设置 EVAL_BASE 时整个测试自动跳过，不影响常规 go test ./...。

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const evalPNG1Hex = "89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c489" +
	"0000000d49444154789c63f8cfc0f01f00050001ff89993d1d0000000049454e44ae426082"

type evalResultItem struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type evalRecorder struct {
	mu    sync.Mutex
	items []evalResultItem
}

func (r *evalRecorder) add(name string, ok bool, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, evalResultItem{Name: name, OK: ok, Detail: detail})
}

func (r *evalRecorder) counts() (passed, failed int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, it := range r.items {
		if it.OK {
			passed++
		} else {
			failed++
		}
	}
	return
}

func (r *evalRecorder) write(path string, meta map[string]interface{}) error {
	r.mu.Lock()
	items := append([]evalResultItem(nil), r.items...)
	r.mu.Unlock()
	passed, failed := 0, 0
	for _, it := range items {
		if it.OK {
			passed++
		} else {
			failed++
		}
	}
	payload := map[string]interface{}{
		"generated_at": time.Now().Format(time.RFC3339),
		"passed":       passed,
		"failed":       failed,
		"total":        len(items),
		"items":        items,
	}
	for k, v := range meta {
		payload[k] = v
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	return os.WriteFile(path, raw, 0o644)
}

type evalSuite struct {
	t   *testing.T
	rec *evalRecorder
	ctx context.Context

	base string
	tag  string

	ownerA *evalUser
	ownerB *evalUser
	ownerC *evalUser

	webA *evalWebSession
	webB *evalWebSession
	webC *evalWebSession

	apiA *clientAPI
	apiB *clientAPI
	apiC *clientAPI

	pngPath string
}

func (s *evalSuite) check(name string, cond bool, format string, args ...interface{}) bool {
	s.t.Helper()
	detail := ""
	if format != "" {
		detail = fmt.Sprintf(format, args...)
	}
	s.rec.add(name, cond, detail)
	if cond {
		s.t.Logf("PASS %s%s", name, evalDetailSuffix(detail))
		return true
	}
	s.t.Errorf("FAIL %s%s", name, evalDetailSuffix(detail))
	return false
}

func evalDetailSuffix(detail string) string {
	if detail == "" {
		return ""
	}
	return " :: " + detail
}

func (s *evalSuite) expectOK(name string, err error) bool {
	s.t.Helper()
	if err == nil {
		return s.check(name, true, "")
	}
	return s.check(name, false, "unexpected error: %v", err)
}

func (s *evalSuite) expectAPIStatus(name string, err error, want int) bool {
	s.t.Helper()
	if err == nil {
		return s.check(name, false, "expected apiError %d, got nil", want)
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return s.check(name, ae.Status == want, "status=%d msg=%q want=%d", ae.Status, ae.Message, want)
	}
	return s.check(name, false, "expected apiError %d, got %T: %v", want, err, err)
}

// ---------------- Web 端辅助（注册/登录/提问/追问/扫码确认） ----------------

var (
	evalCSRFRe1 = regexp.MustCompile(`name="_csrf"\s+value="([^"]+)"`)
	evalCSRFRe2 = regexp.MustCompile(`value="([^"]+)"\s+name="_csrf"`)
)

func evalExtractCSRF(html string) string {
	if m := evalCSRFRe1.FindStringSubmatch(html); len(m) == 2 {
		return m[1]
	}
	if m := evalCSRFRe2.FindStringSubmatch(html); len(m) == 2 {
		return m[1]
	}
	return ""
}

type evalWebSession struct {
	base string
	hc   *http.Client
}

func newEvalWebSession(base string) *evalWebSession {
	jar, _ := cookiejar.New(nil)
	return &evalWebSession{
		base: strings.TrimRight(base, "/"),
		hc: &http.Client{
			Jar:     jar,
			Timeout: 25 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (w *evalWebSession) request(method, path string, form url.Values, referer string) (int, http.Header, []byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, w.base+path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", "TamaBoxEval/1.0")
	if referer != "" {
		req.Header.Set("Referer", w.base+referer)
	}
	resp, err := w.hc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, resp.Header, raw, nil
}

func (w *evalWebSession) getPage(path string) (int, string, http.Header, error) {
	status, hdr, raw, err := w.request(http.MethodGet, path, nil, "")
	return status, string(raw), hdr, err
}

func (w *evalWebSession) csrfFrom(path string) (string, error) {
	status, html, hdr, err := w.getPage(path)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET %s status=%d location=%s", path, status, hdr.Get("Location"))
	}
	token := evalExtractCSRF(html)
	if token == "" {
		return "", fmt.Errorf("csrf not found in %s", path)
	}
	return token, nil
}

func evalSolveMath(question string) (int, error) {
	q := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(question), "="))
	fields := strings.Fields(q)
	if len(fields) != 3 {
		return 0, fmt.Errorf("unexpected math question %q", question)
	}
	a, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, fmt.Errorf("bad operand in %q", question)
	}
	b, err := strconv.Atoi(fields[2])
	if err != nil {
		return 0, fmt.Errorf("bad operand in %q", question)
	}
	switch fields[1] {
	case "+":
		return a + b, nil
	case "-":
		return a - b, nil
	case "×", "*":
		return a * b, nil
	}
	return 0, fmt.Errorf("unknown operator %q", fields[1])
}

func (w *evalWebSession) mathToken(refererPath string) (string, error) {
	status, _, raw, err := w.request(http.MethodGet, "/api/captcha/generate", nil, refererPath)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("captcha generate status=%d body=%s", status, evalSnippet(raw))
	}
	var out struct {
		Data struct {
			ID       string `json:"id"`
			Question string `json:"question"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("captcha json: %v body=%s", err, evalSnippet(raw))
	}
	if out.Data.ID == "" || out.Data.Question == "" {
		return "", fmt.Errorf("captcha payload missing: %s", evalSnippet(raw))
	}
	ans, err := evalSolveMath(out.Data.Question)
	if err != nil {
		return "", err
	}
	return out.Data.ID + ":" + strconv.Itoa(ans), nil
}

func evalSnippet(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}

func evalRandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())[:2*n]
	}
	return hex.EncodeToString(b)
}

type evalUser struct {
	Tag      string
	Domain   string
	Email    string
	Password string
	Name     string
}

func evalRegister(s *evalWebSession, tag string) (*evalUser, error) {
	domain := "ew" + tag + evalRandomHex(3)
	if len(domain) > 20 {
		domain = domain[:20]
	}
	email := domain + "@example.test"
	name := "EvalWin-" + tag
	password := "EvalPass123456"
	csrf, err := s.csrfFrom("/register")
	if err != nil {
		return nil, fmt.Errorf("register csrf: %w", err)
	}
	tok, err := s.mathToken("/register")
	if err != nil {
		return nil, fmt.Errorf("register captcha: %w", err)
	}
	form := url.Values{
		"email":                {email},
		"domain":               {domain},
		"name":                 {name},
		"password":             {password},
		"repeat_password":      {password},
		"g-recaptcha-response": {tok},
		"language":             {"zh-CN"},
		"agree_rules":          {"1"},
		"_csrf":                {csrf},
	}
	status, hdr, raw, err := s.request(http.MethodPost, "/register", form, "/register")
	if err != nil {
		return nil, fmt.Errorf("register post: %w", err)
	}
	if status >= 500 {
		return nil, fmt.Errorf("register status=%d body=%s", status, evalSnippet(raw))
	}
	_ = hdr
	u := &evalUser{Tag: tag, Domain: domain, Email: email, Password: password, Name: name}
	if err := evalLogin(s, u.Email, u.Password); err != nil {
		return nil, fmt.Errorf("login after register: %w (register status=%d loc=%s)", err, status, hdr.Get("Location"))
	}
	return u, nil
}

func evalLogin(s *evalWebSession, email, password string) error {
	csrf, err := s.csrfFrom("/login")
	if err != nil {
		return fmt.Errorf("login csrf: %w", err)
	}
	tok, err := s.mathToken("/login")
	if err != nil {
		return fmt.Errorf("login captcha: %w", err)
	}
	form := url.Values{
		"email":                {email},
		"password":             {password},
		"g-recaptcha-response": {tok},
		"_csrf":                {csrf},
	}
	status, hdr, raw, err := s.request(http.MethodPost, "/login", form, "/login")
	if err != nil {
		return fmt.Errorf("login post: %w", err)
	}
	if status != http.StatusFound {
		return fmt.Errorf("login status=%d body=%s", status, evalSnippet(raw))
	}
	loc := hdr.Get("Location")
	if strings.HasPrefix(loc, "/login") {
		return fmt.Errorf("login rejected, redirect=%s", loc)
	}
	return nil
}

func (w *evalWebSession) ensureLoggedIn(probePath, email, password string) error {
	if status, _, _, err := w.getPage(probePath); err == nil && status == http.StatusOK {
		return nil
	}
	return evalLogin(w, email, password)
}

func evalWebCreateKey(s *evalWebSession, password, device string) (string, error) {
	csrf, err := s.csrfFrom("/user/profile")
	if err != nil {
		return "", fmt.Errorf("profile csrf: %w", err)
	}
	form := url.Values{
		"device":   {device},
		"password": {password},
		"code":     {""},
		"_csrf":    {csrf},
	}
	status, _, raw, err := s.request(http.MethodPost, "/user/profile/client-keys/create", form, "/user/profile")
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("create key status=%d body=%s", status, evalSnippet(raw))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", fmt.Errorf("create key response invalid: %s", evalSnippet(raw))
	}
	return out.Token, nil
}

type evalQuestionRef struct {
	ID    uint
	Token string
}

func evalAsk(s *evalWebSession, domain, content string, private, startChat bool) (*evalQuestionRef, string, error) {
	page := "/_/" + domain
	csrf, err := s.csrfFrom(page)
	if err != nil {
		return nil, "", fmt.Errorf("ask page: %w", err)
	}
	tok, err := s.mathToken(page)
	if err != nil {
		return nil, "", fmt.Errorf("ask captcha: %w", err)
	}
	form := url.Values{
		"_csrf":                {csrf},
		"content":              {content},
		"g-recaptcha-response": {tok},
		"start_chat_val":       {"false"},
	}
	if private {
		form.Set("private", "on")
	}
	if startChat {
		form.Set("start_chat_val", "true")
	}
	status, hdr, raw, err := s.request(http.MethodPost, page, form, page)
	if err != nil {
		return nil, "", err
	}
	loc := hdr.Get("Location")
	if startChat {
		if status != http.StatusFound {
			return nil, string(raw), fmt.Errorf("start chat status=%d body=%s", status, evalSnippet(raw))
		}
		return nil, loc, nil
	}
	if status != http.StatusOK {
		return nil, string(raw), fmt.Errorf("ask status=%d location=%s body=%s", status, loc, evalSnippet(raw))
	}
	body := string(raw)
	re := regexp.MustCompile(regexp.QuoteMeta("/_/"+domain) + `/(\d+)\?t=([A-Za-z0-9]+)`)
	m := re.FindStringSubmatch(body)
	if len(m) != 3 {
		return nil, body, fmt.Errorf("private url not found in success page")
	}
	id64, _ := strconv.ParseUint(m[1], 10, 64)
	return &evalQuestionRef{ID: uint(id64), Token: m[2]}, body, nil
}

func evalPostFollowUp(s *evalWebSession, domain string, q *evalQuestionRef, content string) error {
	qpath := fmt.Sprintf("/_/%s/%d?t=%s", domain, q.ID, url.QueryEscape(q.Token))
	csrf, err := s.csrfFrom(qpath)
	if err != nil {
		return fmt.Errorf("question page: %w", err)
	}
	form := url.Values{
		"_csrf":   {csrf},
		"content": {content},
	}
	postPath := fmt.Sprintf("/_/%s/%d/follow-up?t=%s", domain, q.ID, url.QueryEscape(q.Token))
	status, hdr, raw, err := s.request(http.MethodPost, postPath, form, qpath)
	if err != nil {
		return err
	}
	if status != http.StatusFound {
		return fmt.Errorf("follow-up status=%d body=%s", status, evalSnippet(raw))
	}
	loc := hdr.Get("Location")
	if !strings.Contains(loc, fmt.Sprintf("/%d", q.ID)) {
		return fmt.Errorf("follow-up rejected, redirect=%s", loc)
	}
	return nil
}

func evalWebScanAction(s *evalWebSession, code, action, password string) error {
	path := "/client/scan/" + url.PathEscape(code)
	csrf, err := s.csrfFrom(path)
	if err != nil {
		return fmt.Errorf("scan page: %w", err)
	}
	form := url.Values{
		"_csrf":    {csrf},
		"password": {password},
		"code":     {""},
	}
	status, _, raw, err := s.request(http.MethodPost, path+"/"+action, form, path)
	if err != nil {
		return err
	}
	if status != http.StatusFound {
		return fmt.Errorf("scan %s status=%d body=%s", action, status, evalSnippet(raw))
	}
	return nil
}

// ---------------- 客户端侧辅助 ----------------

func evalTOTPCode(secret string) string {
	clean := strings.ToUpper(strings.TrimSpace(secret))
	clean = strings.TrimRight(clean, "=")
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(clean)
	if err != nil {
		return "000000"
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(time.Now().Unix()/30))
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", bin%1000000)
}

func evalStrPtr(v string) *string { return &v }
func evalIntPtr(v int) *int       { return &v }
func evalBoolPtr(v bool) *bool    { return &v }

func evalDecodePNG(hexStr string) []byte {
	b, _ := hex.DecodeString(hexStr)
	return b
}

var evalImageURLRe = regexp.MustCompile(`^https://[^/\s]+/.+\.(webp|jpe?g|png|gif)$`)

// evalLooksLikeImageURL 校验服务端返回的 CDN 图片地址形态：
// https://<cdn_host>/<storage_key>.<ext>（key 形如 <bucket>/2026/12/<id>.webp）。
func evalLooksLikeImageURL(u string) bool {
	return evalImageURLRe.MatchString(u)
}

func evalReadSSEFrame(resp *http.Response, timeout time.Duration) (sseFrame, error) {
	frames := make(chan sseFrame, 8)
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 4096), 1<<20)
		err := iterSSEFrames(sc, func(f sseFrame) {
			select {
			case frames <- f:
			default:
			}
		})
		done <- err
	}()
	select {
	case f := <-frames:
		return f, nil
	case err := <-done:
		if err == nil {
			err = errors.New("SSE 流提前结束")
		}
		return sseFrame{}, err
	case <-time.After(timeout):
		return sseFrame{}, fmt.Errorf("等待 SSE 帧超时（%v）", timeout)
	}
}

func evalRawRequest(token, method, rawURL string, body io.Reader, contentType string) (int, http.Header, []byte, error) {
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		return 0, nil, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	hc := &http.Client{Timeout: 25 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, resp.Header, raw, nil
}

func TestEvalWindowsClient(t *testing.T) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("EVAL_BASE")), "/")
	if base == "" {
		t.Skip("未设置 EVAL_BASE，跳过真实环境集成测试（使用 -tags eval 并设置 EVAL_BASE 运行）")
	}
	resultsPath := strings.TrimSpace(os.Getenv("EVAL_RESULTS"))
	if resultsPath == "" {
		resultsPath = filepath.Join(os.TempDir(), "client_windows_results.json")
	}

	rec := &evalRecorder{}
	s := &evalSuite{
		t:    t,
		rec:  rec,
		ctx:  context.Background(),
		base: base,
		tag:  evalRandomHex(2),
	}
	t.Cleanup(func() {
		passed, failed := rec.counts()
		if err := rec.write(resultsPath, map[string]interface{}{"base": base}); err != nil {
			t.Logf("写入结果文件失败：%v", err)
		}
		t.Logf("结果汇总：total=%d passed=%d failed=%d -> %s", passed+failed, passed, failed, resultsPath)
	})

	// 0. 站点可达性
	status, _, body, err := evalRawRequest("", http.MethodGet, base+"/healthz", nil, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("测试站点不可达：%s status=%d err=%v body=%s", base, status, err, evalSnippet(body))
	}
	s.check("env.healthz_200", status == http.StatusOK, "status=%d", status)

	// 1. 三个独立用户：ownerA（全功能）、ownerB（TOTP/改密/私聊对方）、ownerC（密钥批量吊销+停用）
	webA := newEvalWebSession(base)
	webB := newEvalWebSession(base)
	webC := newEvalWebSession(base)
	userA, err := evalRegister(webA, "a"+s.tag[:2])
	if err != nil {
		t.Fatalf("注册 ownerA 失败：%v", err)
	}
	userB, err := evalRegister(webB, "b"+s.tag[:2])
	if err != nil {
		t.Fatalf("注册 ownerB 失败：%v", err)
	}
	userC, err := evalRegister(webC, "c"+s.tag[:2])
	if err != nil {
		t.Fatalf("注册 ownerC 失败：%v", err)
	}
	keyA, err := evalWebCreateKey(webA, userA.Password, "win-eval-main")
	if err != nil {
		t.Fatalf("创建 ownerA 密钥失败：%v", err)
	}
	keyB, err := evalWebCreateKey(webB, userB.Password, "win-eval-b")
	if err != nil {
		t.Fatalf("创建 ownerB 密钥失败：%v", err)
	}
	keyC, err := evalWebCreateKey(webC, userC.Password, "win-eval-c")
	if err != nil {
		t.Fatalf("创建 ownerC 密钥失败：%v", err)
	}
	s.ownerA, s.ownerB, s.ownerC = userA, userB, userC
	s.webA, s.webB, s.webC = webA, webB, webC
	s.apiA = newClientAPI(&keyFile{Version: 1, Server: base, Token: keyA})
	s.apiB = newClientAPI(&keyFile{Version: 1, Server: base, Token: keyB})
	s.apiC = newClientAPI(&keyFile{Version: 1, Server: base, Token: keyC})
	s.check("setup.users_and_keys", true, "users=%s,%s,%s", userA.Domain, userB.Domain, userC.Domain)

	pngPath := filepath.Join(t.TempDir(), "tiny.png")
	if err := os.WriteFile(pngPath, evalDecodePNG(evalPNG1Hex), 0o600); err != nil {
		t.Fatalf("写入测试图片失败：%v", err)
	}
	s.pngPath = pngPath

	t.Run("version_and_update", func(t *testing.T) { s.testVersionAndUpdate(t) })
	t.Run("offline_and_errors", func(t *testing.T) { s.testOfflineAndErrors(t) })
	t.Run("settings_profile", func(t *testing.T) { s.testSettingsProfile(t) })
	t.Run("questions", func(t *testing.T) { s.testQuestions(t) })
	t.Run("chats", func(t *testing.T) { s.testChats(t) })
	t.Run("votes", func(t *testing.T) { s.testVotes(t) })
	t.Run("client_keys", func(t *testing.T) { s.testClientKeys(t) })
	t.Run("totp_and_password", func(t *testing.T) { s.testTOTPAndPassword(t) })
	t.Run("deactivate", func(t *testing.T) { s.testDeactivate(t) })
	t.Run("scan", func(t *testing.T) { s.testScan(t) })
	t.Run("notifications", func(t *testing.T) { s.testNotifications(t) })

	if passed, failed := rec.counts(); failed > 0 {
		t.Errorf("E2E 结果：passed=%d failed=%d", passed, failed)
	}
}

// ---------------- 各功能模块 ----------------

func (s *evalSuite) testVersionAndUpdate(t *testing.T) {
	ctx := s.ctx
	s.check("env.client_version", currentClientVersion() == "1.0.5.5", "clientVersion=%q", clientVersion)

	// 站点版本接口
	info, err := fetchServerVersion(ctx, s.base)
	if s.expectOK("version.fetch_server", err) && info != nil {
		s.check("version.server_latest", info.LatestVersion == "1.2.0", "latest=%q", info.LatestVersion)
		s.check("version.server_min", info.MinVersion == "1.0.0", "min=%q", info.MinVersion)
		s.check("version.server_download_url", strings.Contains(info.DownloadURL, "github.com/tamakyi/tamabox-client"), "url=%q", info.DownloadURL)
		s.check("version.server_static", info.StaticVersion != "" && len(info.StaticDigest) == 64 && info.StaticManifest == "/static/manifest.json",
			"static_version=%q digest_len=%d manifest=%q", info.StaticVersion, len(info.StaticDigest), info.StaticManifest)
	}

	// GitHub 不可用 → 站点兜底，仍应提示可用更新
	origGH := githubLatestReleaseURL
	ghFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghFail.Close()
	githubLatestReleaseURL = ghFail.URL
	ghStatus, err := fetchVersionStatus(ctx, s.base)
	if s.expectOK("version.status_github_fail", err) && ghStatus != nil {
		s.check("version.fallback_server_update_available", ghStatus.UpdateAvailable && ghStatus.Latest == "1.2.0" && ghStatus.Min == "1.0.0" && ghStatus.Current == "1.0.5.5" && !ghStatus.Unsupported,
			"status=%+v", *ghStatus)
		s.check("version.fallback_server_download_url", strings.Contains(ghStatus.DownloadURL, "github.com/tamakyi/tamabox-client"), "url=%q", ghStatus.DownloadURL)
	}

	// GitHub 可用且版本更高 → GitHub 优先，最低版本取站点
	ghOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.5.0","assets":[{"name":"tamabox-client-latest.exe","browser_download_url":"https://github.com/tamakyi/tamabox-client/releases/download/v2.5.0/tamabox-client-latest.exe"}]}`))
	}))
	defer ghOK.Close()
	githubLatestReleaseURL = ghOK.URL
	ghStatus2, err := fetchVersionStatus(ctx, s.base)
	if s.expectOK("version.status_github_ok", err) && ghStatus2 != nil {
		s.check("version.github_priority", ghStatus2.Latest == "2.5.0" && strings.Contains(ghStatus2.DownloadURL, "v2.5.0") && ghStatus2.Min == "1.0.0" && ghStatus2.UpdateAvailable,
			"status=%+v", *ghStatus2)
	}
	githubLatestReleaseURL = origGH
}

func (s *evalSuite) testOfflineAndErrors(t *testing.T) {
	ctx := s.ctx

	// 站点不可达
	dead := newClientAPI(&keyFile{Version: 1, Server: "http://127.0.0.1:1", Token: "tbk_whatever"})
	_, err := dead.Profile(ctx)
	if s.check("offline.profile_network_error", err != nil && !errors.Is(err, errClientKeyInvalid), "err=%v", err) {
		s.check("offline.profile_error_text", strings.Contains(err.Error(), "网络不可用") || strings.Contains(err.Error(), "站点无法访问"), "msg=%q", err.Error())
	}
	_, err = fetchServerVersion(ctx, "http://127.0.0.1:1")
	s.check("offline.version_network_error", err != nil, "err=%v", err)

	// 请求超时
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	_, err = s.apiA.Profile(expired)
	if s.check("offline.profile_timeout", err != nil, "err=%v", err) {
		s.check("offline.profile_timeout_text", strings.Contains(err.Error(), "请求超时"), "msg=%q", err.Error())
	}

	// 无效密钥映射为 errClientKeyInvalid(401)
	bad := newClientAPI(&keyFile{Version: 1, Server: s.base, Token: "tbk_invalid_0000000000000000000000000000000000000000000000000000"})
	_, err = bad.Profile(ctx)
	s.check("offline.invalid_key_is_401", errors.Is(err, errClientKeyInvalid), "err=%v", err)

	// 扫码/版本接口遇到不可达站点
	_, err = startScan(ctx, "http://127.0.0.1:1", "dev")
	s.check("offline.scan_network_error", err != nil, "err=%v", err)

	// 站点 URL 校验（http 仅允许回环）
	if _, err := validateServerURL("http://example.com"); err == nil {
		s.check("offline.validate_http_remote_rejected", false, "expected reject")
	} else {
		s.check("offline.validate_http_remote_rejected", true, "err=%v", err)
	}
	if v, err := validateServerURL("http://127.0.0.1:5893/"); err == nil && v == "http://127.0.0.1:5893" {
		s.check("offline.validate_loopback_ok", true, "")
	} else {
		s.check("offline.validate_loopback_ok", false, "v=%q err=%v", v, err)
	}
	if v, err := validateServerURL("https://box.example.com"); err == nil && v == "https://box.example.com" {
		s.check("offline.validate_https_ok", true, "")
	} else {
		s.check("offline.validate_https_ok", false, "v=%q err=%v", v, err)
	}
}

func (s *evalSuite) testSettingsProfile(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiA
	u := s.ownerA

	// Profile
	prof, err := api.Profile(ctx)
	if s.expectOK("settings.profile", err) && prof != nil {
		s.check("settings.profile_identity", prof.User.Domain == u.Domain && prof.User.Name == u.Name,
			"domain=%q name=%q", prof.User.Domain, prof.User.Name)
		s.check("settings.profile_shape", len(prof.Features) > 0 && prof.Limits.AnswerContentLen > 0 && prof.Limits.ChatMaxMessages > 0 && !prof.ServerTime.IsZero(),
			"features=%d limits=%+v", len(prof.Features), prof.Limits)
	}

	// GetSettings
	st, err := api.GetSettings(ctx)
	if s.expectOK("settings.get", err) && st != nil {
		s.check("settings.get_identity", st.User.Email == u.Email && st.User.Domain == u.Domain, "email=%q domain=%q", st.User.Email, st.User.Domain)
		s.check("settings.get_themes", len(st.Themes) > 0 && st.Themes[0].Slug != "", "themes=%d", len(st.Themes))
		s.check("settings.get_key_policy", st.ClientKeyPolicy.LifetimeDays == 365 && st.ClientKeyPolicy.MaxActive == 10,
			"policy=%+v", st.ClientKeyPolicy)
		s.check("settings.get_limits", st.Limits.MaxFollowUpCount > 0 && st.Limits.MaxTags > 0 && st.Limits.QuotaLimitMax > 0,
			"limits=%+v", st.Limits)
		s.check("settings.get_features", len(st.Features) >= 3, "features=%d", len(st.Features))
	}

	// 更新资料（部分字段）
	err = api.UpdateProfile(ctx, map[string]interface{}{
		"name":     "EvalWin-" + s.tag,
		"intro":    "客户端评测简介",
		"bililink": "https://example.test/bili",
	})
	s.expectOK("settings.update_profile", err)
	prof2, err := api.Profile(ctx)
	if s.expectOK("settings.profile_after_update", err) && prof2 != nil {
		s.check("settings.update_profile_name", prof2.User.Name == "EvalWin-"+s.tag, "name=%q", prof2.User.Name)
	}
	st2, err := api.GetSettings(ctx)
	if s.expectOK("settings.get_after_update", err) && st2 != nil {
		s.check("settings.update_profile_fields", st2.Profile.Intro == "客户端评测简介" && st2.Profile.BiliLink == "https://example.test/bili",
			"intro=%q bili=%q", st2.Profile.Intro, st2.Profile.BiliLink)
		// 未提交字段沿用原值（链接不应被清空）
		s.check("settings.update_profile_partial_keep", st2.Profile.AcFunLink == "none", "acfun=%q", st2.Profile.AcFunLink)
	}

	// 四语言 i18n：切换账号语言后错误文案随之变化
	langCases := []struct {
		lang    string
		wantMsg string
	}{
		{"en-US", "Question not found"},
		{"ja-JP", "質問が見つかりません"},
		{"zh-TW", "提問不存在"},
		{"zh-CN", "提问不存在"},
	}
	for _, c := range langCases {
		if err := api.UpdateProfile(ctx, map[string]interface{}{"language": c.lang}); err != nil {
			s.check("settings.i18n_"+c.lang, false, "update language err=%v", err)
			continue
		}
		_, err := api.GetQuestion(ctx, 99999999)
		msg := ""
		var ae *apiError
		if errors.As(err, &ae) {
			msg = ae.Message
		}
		s.check("settings.i18n_"+c.lang, msg == c.wantMsg, "msg=%q want=%q", msg, c.wantMsg)
	}

	// 主题
	if st != nil && len(st.Themes) > 0 {
		slug := ""
		for _, th := range st.Themes {
			if th.Slug != "" {
				slug = th.Slug
				break
			}
		}
		if slug != "" {
			err = api.UpdateTheme(ctx, slug)
			s.expectOK("settings.theme_set", err)
			st3, err := api.GetSettings(ctx)
			if s.expectOK("settings.theme_get", err) && st3 != nil {
				s.check("settings.theme_persisted", st3.Profile.Theme == slug, "theme=%q want=%q", st3.Profile.Theme, slug)
			}
		}
		err = api.UpdateTheme(ctx, "no-such-theme-xyz")
		s.expectAPIStatus("settings.theme_invalid_rejected", err, http.StatusBadRequest)
		err = api.UpdateTheme(ctx, "")
		s.expectOK("settings.theme_reset", err)
	}

	// 私聊设置与边界钳制
	err = api.UpdateChatSettings(ctx, 15, 0)
	s.expectOK("settings.chat_update", err)
	stChat, err := api.GetSettings(ctx)
	if s.expectOK("settings.chat_get", err) && stChat != nil {
		s.check("settings.chat_values", stChat.User.ChatMaxMessages == 15 && stChat.User.DailyMessageLimit == 0,
			"max=%d daily=%d", stChat.User.ChatMaxMessages, stChat.User.DailyMessageLimit)
	}
	err = api.UpdateChatSettings(ctx, 0, -5)
	s.expectOK("settings.chat_clamp_request", err)
	stChat2, err := api.GetSettings(ctx)
	if s.expectOK("settings.chat_clamp_get", err) && stChat2 != nil {
		s.check("settings.chat_clamped", stChat2.User.ChatMaxMessages == 1 && stChat2.User.DailyMessageLimit == 0,
			"max=%d daily=%d", stChat2.User.ChatMaxMessages, stChat2.User.DailyMessageLimit)
	}
	err = api.UpdateChatSettings(ctx, 20, 0)
	s.expectOK("settings.chat_restore", err)

	// 功能开关：开启私聊；定量与定时模式；非法值拒绝
	err = api.UpdateFeature(ctx, map[string]interface{}{
		"feature": "chat", "enabled": true, "quota_limit": 5, "mode": "always",
	})
	s.expectOK("settings.feature_chat_enable", err)
	stFeat, err := api.GetSettings(ctx)
	if s.expectOK("settings.feature_chat_get", err) && stFeat != nil {
		fc, ok := stFeat.Features["chat"]
		s.check("settings.feature_chat_open", ok && fc.Enabled && fc.Open, "chat=%+v ok=%v", fc, ok)
		s.check("settings.feature_chat_quota_zero", fc.QuotaLimit == 0, "quota_limit=%d（私聊应强制清零）", fc.QuotaLimit)
	}
	err = api.UpdateFeature(ctx, map[string]interface{}{
		"feature": "question", "enabled": true, "quota_limit": 5, "mode": "always",
	})
	s.expectOK("settings.feature_question_quota", err)
	err = api.ResetFeatureQuota(ctx, "question")
	s.expectOK("settings.feature_reset_quota", err)
	err = api.ResetFeatureQuota(ctx, "not_a_feature")
	s.expectAPIStatus("settings.feature_reset_invalid", err, http.StatusBadRequest)
	err = api.UpdateFeature(ctx, map[string]interface{}{"feature": "not_a_feature", "enabled": true})
	s.expectAPIStatus("settings.feature_update_invalid", err, http.StatusBadRequest)
	err = api.UpdateFeature(ctx, map[string]interface{}{"feature": "question", "mode": "bogus-mode"})
	s.expectAPIStatus("settings.feature_mode_invalid", err, http.StatusBadRequest)

	// 定时窗口模式：未来窗口 → enabled 但当前 Open=false
	openAt := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	closeAt := time.Now().Add(4 * time.Hour).Format(time.RFC3339)
	err = api.UpdateFeature(ctx, map[string]interface{}{
		"feature": "question", "enabled": true, "mode": "window", "open_at": openAt, "close_at": closeAt,
	})
	s.expectOK("settings.feature_window_set", err)
	stFeat2, err := api.GetSettings(ctx)
	if s.expectOK("settings.feature_window_get", err) && stFeat2 != nil {
		fq := stFeat2.Features["question"]
		s.check("settings.feature_window_state", fq.Enabled && !fq.Open && fq.Mode == "window" && fq.Reason != "",
			"question=%+v", fq)
	}
	// 恢复提问功能常开，避免影响后续提问用例
	err = api.UpdateFeature(ctx, map[string]interface{}{
		"feature": "question", "enabled": true, "quota_limit": 0, "mode": "always",
	})
	s.expectOK("settings.feature_question_restore", err)
	stFeat3, err := api.GetSettings(ctx)
	if s.expectOK("settings.feature_question_restore_get", err) && stFeat3 != nil {
		fq := stFeat3.Features["question"]
		s.check("settings.feature_question_restored_open", fq.Enabled && fq.Open && fq.QuotaLimit == 0, "question=%+v", fq)
	}

	// 页面密码 / 提问密码
	err = api.UpdatePagePassword(ctx, "pagepass1")
	s.expectOK("settings.page_password_set", err)
	err = api.UpdatePagePassword(ctx, "123")
	s.expectAPIStatus("settings.page_password_too_short", err, http.StatusBadRequest)
	stSec, err := api.GetSettings(ctx)
	if s.expectOK("settings.page_password_get", err) && stSec != nil {
		s.check("settings.page_password_enabled", stSec.Security.HasPagePassword, "has=%v", stSec.Security.HasPagePassword)
	}
	err = api.UpdatePagePassword(ctx, "")
	s.expectOK("settings.page_password_clear", err)

	err = api.UpdateAskPassword(ctx, "askpass1")
	s.expectOK("settings.ask_password_set", err)
	stSec2, err := api.GetSettings(ctx)
	if s.expectOK("settings.ask_password_get", err) && stSec2 != nil {
		s.check("settings.ask_password_enabled", stSec2.Security.HasAskPassword, "has=%v", stSec2.Security.HasAskPassword)
	}
	err = api.UpdateAskPassword(ctx, "")
	s.expectOK("settings.ask_password_clear", err)

	// 骚扰防护 / 屏蔽词 / 审核严格度 / 标签
	err = api.UpdateHarassment(ctx, true)
	s.expectOK("settings.harassment_on", err)
	stH, err := api.GetSettings(ctx)
	if s.expectOK("settings.harassment_get", err) && stH != nil {
		s.check("settings.harassment_value", stH.Security.HarassmentRegisterOnly, "value=%v", stH.Security.HarassmentRegisterOnly)
	}
	err = api.UpdateHarassment(ctx, false)
	s.expectOK("settings.harassment_off", err)

	// 屏蔽词仅按逗号（含全角）分词：去空白、去重并归一为半角逗号；单词超过 10 字符拒绝
	err = api.UpdateBlockWords(ctx, "badword1，badword1, 过滤词 ")
	s.expectOK("settings.block_words_set", err)
	stB, err := api.GetSettings(ctx)
	if s.expectOK("settings.block_words_get", err) && stB != nil {
		s.check("settings.block_words_normalized", stB.Security.BlockWords == "badword1,过滤词", "words=%q", stB.Security.BlockWords)
	}
	err = api.UpdateBlockWords(ctx, "12345678901")
	s.expectAPIStatus("settings.block_words_too_long", err, http.StatusBadRequest)
	err = api.UpdateBlockWords(ctx, "")
	s.expectOK("settings.block_words_clear", err)

	err = api.UpdateModerationStrictness(ctx, "strict")
	s.expectOK("settings.strictness_strict", err)
	stS, err := api.GetSettings(ctx)
	if s.expectOK("settings.strictness_get", err) && stS != nil {
		s.check("settings.strictness_effective", stS.Security.ModerationStrictness == "strict" && stS.Security.EffectiveStrictness == "strict",
			"set=%q eff=%q", stS.Security.ModerationStrictness, stS.Security.EffectiveStrictness)
	}
	err = api.UpdateModerationStrictness(ctx, "lax")
	s.expectOK("settings.strictness_lax", err)
	stS2, err := api.GetSettings(ctx)
	if s.expectOK("settings.strictness_lax_get", err) && stS2 != nil {
		s.check("settings.strictness_lax_effective", stS2.Security.EffectiveStrictness == "lax", "eff=%q", stS2.Security.EffectiveStrictness)
	}
	err = api.UpdateModerationStrictness(ctx, "standard")
	s.expectOK("settings.strictness_standard", err)
	err = api.UpdateModerationStrictness(ctx, "bogus")
	s.expectAPIStatus("settings.strictness_invalid", err, http.StatusBadRequest)

	err = api.UpdateTags(ctx, "e2e,tag1，中文标签", true)
	s.expectOK("settings.tags_set", err)
	stT, err := api.GetSettings(ctx)
	if s.expectOK("settings.tags_get", err) && stT != nil {
		s.check("settings.tags_values", stT.User.Tags == "e2e,tag1,中文标签" && stT.User.ShowInHome, "tags=%q show=%v", stT.User.Tags, stT.User.ShowInHome)
	}
	err = api.UpdateTags(ctx, "", false)
	s.expectOK("settings.tags_clear", err)

	// 未封装端点：GET /insights（客户端当前未提供封装方法，此处直调验证服务端可用性）
	var insights map[string]interface{}
	err = api.doJSON(ctx, http.MethodGet, "/api/v1/client/insights", nil, nil, &insights)
	if s.expectOK("settings.insights_raw", err) {
		s.check("settings.insights_payload", len(insights) > 0, "keys=%d", len(insights))
	}
}

func (s *evalSuite) testQuestions(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiA
	domain := s.ownerA.Domain
	marker := "EVALQ" + s.tag

	// 关闭私聊之外的干扰后提问：q1 公开、q2 私密、q3 追问用、q4 删除用
	anon1 := newEvalWebSession(s.base)
	q1, _, err := evalAsk(anon1, domain, marker+" 公开问题一", false, false)
	if err != nil || q1 == nil {
		s.check("questions.ask_q1", false, "err=%v", err)
		t.Fatalf("无法创建提问基线，后续用例跳过：%v", err)
	}
	s.check("questions.ask_q1", q1.ID > 0 && q1.Token != "", "id=%d", q1.ID)

	anon2 := newEvalWebSession(s.base)
	q2, _, err := evalAsk(anon2, domain, marker+" 私密问题二", true, false)
	if err != nil || q2 == nil {
		s.check("questions.ask_q2_private", false, "err=%v", err)
		t.Fatalf("无法创建私密提问：%v", err)
	}
	s.check("questions.ask_q2_private", q2.ID > 0, "id=%d", q2.ID)

	anon3 := newEvalWebSession(s.base)
	q3, _, err := evalAsk(anon3, domain, marker+" 带图与追问问题三", false, false)
	if err != nil || q3 == nil {
		s.check("questions.ask_q3", false, "err=%v", err)
		t.Fatalf("无法创建提问 q3：%v", err)
	}
	s.check("questions.ask_q3", q3.ID > 0, "id=%d", q3.ID)

	anon4 := newEvalWebSession(s.base)
	q4, _, err := evalAsk(anon4, domain, marker+" 删除用例问题四", false, false)
	if err != nil || q4 == nil {
		s.check("questions.ask_q4", false, "err=%v", err)
		t.Fatalf("无法创建提问 q4：%v", err)
	}
	s.check("questions.ask_q4", q4.ID > 0, "id=%d", q4.ID)

	// 列表：统计、筛选、搜索、分页、排序
	list, err := api.ListQuestions(ctx, clientQuestionListFilter{Limit: 50})
	if s.expectOK("questions.list", err) && list != nil {
		s.check("questions.list_stats", list.Stats != nil && list.Stats.Total >= 4 && list.Stats.Unanswered >= 4, "stats=%+v", list.Stats)
		found := map[uint]bool{}
		for _, it := range list.Items {
			found[it.ID] = true
		}
		s.check("questions.list_contains", found[q1.ID] && found[q2.ID] && found[q3.ID] && found[q4.ID], "ids=%v", found)
	}

	unanswered, err := api.ListQuestions(ctx, clientQuestionListFilter{Status: "unanswered"})
	if s.expectOK("questions.list_unanswered", err) && unanswered != nil {
		for _, it := range unanswered.Items {
			if it.IsAnswered {
				s.check("questions.list_unanswered_filter", false, "answered item %d in unanswered filter", it.ID)
				break
			}
		}
		s.check("questions.list_unanswered_filter", true, "items=%d", len(unanswered.Items))
	}

	privateList, err := api.ListQuestions(ctx, clientQuestionListFilter{Type: "private_question"})
	if s.expectOK("questions.list_private_filter", err) && privateList != nil {
		onlyPrivate := true
		foundQ2 := false
		for _, it := range privateList.Items {
			if !it.IsPrivate {
				onlyPrivate = false
			}
			if it.ID == q2.ID {
				foundQ2 = true
			}
		}
		s.check("questions.list_private_filter", onlyPrivate && foundQ2, "only_private=%v found_q2=%v", onlyPrivate, foundQ2)
	}

	search, err := api.ListQuestions(ctx, clientQuestionListFilter{Query: marker + " 公开问题一"})
	if s.expectOK("questions.search", err) && search != nil {
		s.check("questions.search_hit", len(search.Items) == 1 && search.Items[0].ID == q1.ID, "items=%d", len(search.Items))
	}

	page1, err := api.ListQuestions(ctx, clientQuestionListFilter{Limit: 2, Sort: "oldest"})
	if s.expectOK("questions.page1", err) && page1 != nil {
		s.check("questions.page1_shape", len(page1.Items) == 2 && page1.HasMore && page1.NextCursor != "", "items=%d has_more=%v", len(page1.Items), page1.HasMore)
		if page1.NextCursor != "" {
			page2, err := api.ListQuestions(ctx, clientQuestionListFilter{Limit: 2, Sort: "oldest", Cursor: page1.NextCursor})
			if s.expectOK("questions.page2", err) && page2 != nil {
				s.check("questions.page2_distinct", len(page2.Items) > 0 && page2.Items[0].ID != page1.Items[0].ID && page2.Items[0].ID != page1.Items[1].ID,
					"page1=%d,%d page2_first=%d", page1.Items[0].ID, page1.Items[1].ID, page2.Items[0].ID)
			}
		}
	}

	// 详情
	detail, err := api.GetQuestion(ctx, q1.ID)
	if s.expectOK("questions.detail", err) && detail != nil {
		s.check("questions.detail_content", strings.Contains(detail.Content, marker+" 公开问题一") && !detail.IsAnswered && len(detail.FollowUps) == 0 && detail.AskImages != nil && detail.AnswerImages != nil,
			"content=%q answered=%v", detail.Content, detail.IsAnswered)
	}
	_, err = api.GetQuestion(ctx, 99999999)
	s.expectAPIStatus("questions.detail_not_found", err, http.StatusNotFound)

	// 已读 / 未读 / 置顶 / 下一条未读
	s.expectOK("questions.set_read", api.QuestionSetRead(ctx, q1.ID))
	d1, err := api.GetQuestion(ctx, q1.ID)
	if s.expectOK("questions.detail_after_read", err) && d1 != nil {
		s.check("questions.is_read_true", d1.IsRead, "is_read=%v", d1.IsRead)
	}
	s.expectOK("questions.set_unread", api.QuestionSetUnread(ctx, q1.ID))
	d2, err := api.GetQuestion(ctx, q1.ID)
	if s.expectOK("questions.detail_after_unread", err) && d2 != nil {
		s.check("questions.is_read_false", !d2.IsRead, "is_read=%v", d2.IsRead)
	}
	pinned, err := api.QuestionTogglePin(ctx, q1.ID)
	if s.expectOK("questions.pin", err) {
		s.check("questions.pin_true", pinned, "is_pinned=%v", pinned)
	}
	unpinned, err := api.QuestionTogglePin(ctx, q1.ID)
	if s.expectOK("questions.unpin", err) {
		s.check("questions.pin_false", !unpinned, "is_pinned=%v", unpinned)
	}
	nextID, err := api.QuestionNextUnread(ctx, q1.ID)
	if s.expectOK("questions.next_unread", err) {
		s.check("questions.next_unread_id", nextID == q2.ID || nextID == q3.ID || nextID == q4.ID, "next=%d", nextID)
	}

	// 文本回答，已回答的提问不可改回未读
	msg, answered, err := api.AnswerQuestion(ctx, q1.ID, "文本回答 E2E "+s.tag, "")
	if s.expectOK("questions.answer_text", err) && answered != nil {
		s.check("questions.answer_text_result", msg != "" && answered.IsAnswered && answered.Answer == "文本回答 E2E "+s.tag && answered.AnsweredAt != nil,
			"msg=%q answered=%v answer=%q", msg, answered.IsAnswered, answered.Answer)
	}
	err = api.QuestionSetUnread(ctx, q1.ID)
	s.expectAPIStatus("questions.unread_answered_conflict", err, http.StatusConflict)

	// 带图回答（multipart → 图片存储）
	q3p, err := api.GetQuestion(ctx, q3.ID)
	if s.expectOK("questions.q3_detail", err) && q3p != nil {
		s.check("questions.q3_unanswered", !q3p.IsAnswered, "answered=%v", q3p.IsAnswered)
	}
	_, answeredImg, err := api.AnswerQuestion(ctx, q3.ID, "带图回答 E2E", s.pngPath)
	if s.expectOK("questions.answer_image", err) && answeredImg != nil {
		s.check("questions.answer_image_url", len(answeredImg.AnswerImages) == 1 && evalLooksLikeImageURL(answeredImg.AnswerImages[0]),
			"images=%v", answeredImg.AnswerImages)
	}

	// 追问：提问者用 token 追问 → 箱主查看并作答
	if err := evalPostFollowUp(anon3, domain, q3, "追问内容 E2E "+s.tag); err != nil {
		s.check("questions.followup_post", false, "err=%v", err)
	} else {
		s.check("questions.followup_post", true, "")
	}
	q3f, err := api.GetQuestion(ctx, q3.ID)
	var followUpID uint
	if s.expectOK("questions.followup_list", err) && q3f != nil {
		if len(q3f.FollowUps) == 1 {
			followUpID = q3f.FollowUps[0].ID
		}
		s.check("questions.followup_present", len(q3f.FollowUps) == 1 && q3f.FollowUps[0].Answer == "" && strings.Contains(q3f.FollowUps[0].Content, "追问内容 E2E"),
			"followups=%+v", q3f.FollowUps)
	}
	if followUpID != 0 {
		fmsg, fAnswered, err := api.AnswerFollowUp(ctx, q3.ID, followUpID, "追问回答 E2E "+s.tag)
		if s.expectOK("questions.followup_answer", err) && fAnswered != nil {
			ok := false
			for _, fu := range fAnswered.FollowUps {
				if fu.ID == followUpID && fu.Answer == "追问回答 E2E "+s.tag {
					ok = true
				}
			}
			s.check("questions.followup_answer_result", fmsg != "" && ok, "msg=%q followups=%+v", fmsg, fAnswered.FollowUps)
		}
		_, _, err = api.AnswerFollowUp(ctx, q3.ID, 99999999, "不应成功的追问回答")
		s.expectAPIStatus("questions.followup_answer_missing", err, http.StatusNotFound)
	}

	// 置私密 / 公开
	s.expectOK("questions.set_private", api.QuestionSetPrivate(ctx, q1.ID))
	if d, err := api.GetQuestion(ctx, q1.ID); err == nil && d != nil {
		s.check("questions.is_private_true", d.IsPrivate, "is_private=%v", d.IsPrivate)
	}
	s.expectOK("questions.set_public", api.QuestionSetPublic(ctx, q1.ID))
	if d, err := api.GetQuestion(ctx, q1.ID); err == nil && d != nil {
		s.check("questions.is_private_false", !d.IsPrivate, "is_private=%v", d.IsPrivate)
	}

	// 删除
	s.expectOK("questions.delete", api.QuestionDelete(ctx, q4.ID))
	_, err = api.GetQuestion(ctx, q4.ID)
	s.expectAPIStatus("questions.deleted_not_found", err, http.StatusNotFound)
	afterDelete, err := api.ListQuestions(ctx, clientQuestionListFilter{Query: marker + " 删除用例问题四"})
	if s.expectOK("questions.deleted_search", err) && afterDelete != nil {
		s.check("questions.deleted_gone_from_list", len(afterDelete.Items) == 0, "items=%d", len(afterDelete.Items))
	}
}

func (s *evalSuite) testChats(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiA
	domain := s.ownerA.Domain
	marker := "EVALCHAT" + s.tag

	// ownerB（登录会话）向 ownerA 发起私聊（首条消息同时进入提问箱私聊列表）
	chatContent := marker + " 发起私聊"
	if err := s.webB.ensureLoggedIn("/user/profile", s.ownerB.Email, s.ownerB.Password); err != nil {
		s.check("chats.asker_session", false, "err=%v", err)
	}
	if _, loc, err := evalAsk(s.webB, domain, chatContent, false, true); err != nil {
		s.check("chats.start", false, "err=%v loc=%s", err, loc)
	} else {
		s.check("chats.start", strings.Contains(loc, "/_/"+domain) || loc == "", "redirect=%s", loc)
	}

	list, err := api.ListChats(ctx, "", 50)
	var convToken string
	if s.expectOK("chats.list", err) && list != nil {
		for _, it := range list.Items {
			if strings.Contains(it.FirstMessage, marker) {
				convToken = it.Token
				s.check("chats.list_item", it.MessageCount == 1 && it.MaxMessages >= 1 && !it.IsBlocked && !it.IsClosed,
					"item=%+v", it)
				break
			}
		}
		s.check("chats.list_found", convToken != "", "total=%d", list.Total)
	}
	if convToken == "" {
		t.Fatalf("未找到新建私聊会话（消息：%s），后续私聊用例跳过", chatContent)
	}

	detail, err := api.GetChat(ctx, convToken)
	if s.expectOK("chats.detail", err) && detail != nil {
		s.check("chats.detail_shape", len(detail.Messages) == 1 && detail.CanSend && detail.ChatEnabled && detail.MaxMessages >= 1 && detail.ChatMessageLimit > 0,
			"messages=%d can_send=%v chat_enabled=%v max=%d", len(detail.Messages), detail.CanSend, detail.ChatEnabled, detail.MaxMessages)
	}

	// 发送文本消息
	sent, ref, err := api.SendChatMessage(ctx, convToken, "客户端回复 E2E "+s.tag, "")
	if s.expectOK("chats.send_text", err) && sent != nil {
		s.check("chats.send_text_result", sent.Mine && sent.Content == "客户端回复 E2E "+s.tag && ref != nil && ref.MessageCount == 2,
			"msg=%+v ref=%+v", sent, ref)
	}

	// 发送图片消息（空文本 + 图片）
	sentImg, _, err := api.SendChatMessage(ctx, convToken, "", s.pngPath)
	if s.expectOK("chats.send_image", err) && sentImg != nil {
		s.check("chats.send_image_result", len(sentImg.Images) == 1 && evalLooksLikeImageURL(sentImg.Images[0]),
			"images=%v", sentImg.Images)
	}

	// 拉黑/取消拉黑
	blocked, err := api.ToggleChatBlock(ctx, convToken)
	if s.expectOK("chats.block", err) {
		s.check("chats.block_true", blocked, "is_blocked=%v", blocked)
	}
	if d, err := api.GetChat(ctx, convToken); err == nil && d != nil {
		s.check("chats.block_persisted", d.IsBlocked, "is_blocked=%v", d.IsBlocked)
	}
	unblocked, err := api.ToggleChatBlock(ctx, convToken)
	if s.expectOK("chats.unblock", err) {
		s.check("chats.block_false", !unblocked, "is_blocked=%v", unblocked)
	}

	// 删除会话
	s.expectOK("chats.delete", api.DeleteChat(ctx, convToken))
	_, err = api.GetChat(ctx, convToken)
	s.expectAPIStatus("chats.deleted_not_found", err, http.StatusNotFound)
	list2, err := api.ListChats(ctx, "", 50)
	if s.expectOK("chats.list_after_delete", err) && list2 != nil {
		still := false
		for _, it := range list2.Items {
			if it.Token == convToken {
				still = true
			}
		}
		s.check("chats.deleted_gone_from_list", !still, "")
	}
}

func (s *evalSuite) testVotes(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiA
	title := "E2E 投票 " + s.tag

	// 观察期拦截：本次运行第 3 个注册的 ownerC 进入 24h 观察期，客户端创建投票应 403
	// （与网页端 VoteCreate 观察期口径一致；ownerA 为第 1 个注册，不受限）
	_, err := s.apiC.CreateVote(ctx, clientVotePayload{
		Title: evalStrPtr("观察期投票 " + s.tag), Description: evalStrPtr("应被拒绝"),
		Type: evalStrPtr("single"), Visibility: evalStrPtr("public"), VoterScope: evalStrPtr("anyone"),
		ShowResult: evalStrPtr("after_vote"), MaxChoices: evalIntPtr(1), AllowCustom: evalBoolPtr(false),
		QuotaLimit: evalIntPtr(0), Options: []string{"甲", "乙"},
	})
	s.expectAPIStatus("votes.cooldown_forbidden", err, http.StatusForbidden)

	// 创建草稿
	created, err := api.CreateVote(ctx, clientVotePayload{
		Title: evalStrPtr(title), Description: evalStrPtr("客户端评测用投票"),
		Type: evalStrPtr("single"), Visibility: evalStrPtr("public"), VoterScope: evalStrPtr("anyone"),
		ShowResult: evalStrPtr("after_vote"), MaxChoices: evalIntPtr(1), AllowCustom: evalBoolPtr(false),
		QuotaLimit: evalIntPtr(0), Options: []string{"选项 A", "选项 B"},
	})
	if !s.expectOK("votes.create_draft", err) || created == nil {
		t.Fatalf("创建投票失败，后续投票用例跳过：%v", err)
	}
	voteID := created.Vote.ID
	s.check("votes.create_draft_shape", voteID > 0 && created.Vote.Status == "draft" && len(created.Options) == 2 && created.CanEdit && created.CanPublish,
		"id=%d status=%q options=%d can_edit=%v can_publish=%v", voteID, created.Vote.Status, len(created.Options), created.CanEdit, created.CanPublish)

	detail, err := api.GetVote(ctx, voteID)
	if s.expectOK("votes.get_draft", err) && detail != nil {
		s.check("votes.get_draft_shape", detail.Vote.Title == title && len(detail.Options) == 2 && detail.LockedContent == false,
			"title=%q options=%d locked=%v", detail.Vote.Title, len(detail.Options), detail.LockedContent)
	}

	// 草稿完整编辑：改标题与选项
	updated, err := api.UpdateVote(ctx, voteID, clientVotePayload{
		Title: evalStrPtr(title + "（改）"), Options: []string{"选项 A2", "选项 B2", "选项 C2"},
	})
	if s.expectOK("votes.update_draft", err) && updated != nil {
		s.check("votes.update_draft_result", updated.Vote.Title == title+"（改）" && len(updated.Options) == 3,
			"title=%q options=%d", updated.Vote.Title, len(updated.Options))
	}

	draftList, err := api.ListVotes(ctx, "draft", "", 50)
	if s.expectOK("votes.list_draft", err) && draftList != nil {
		found := false
		for _, it := range draftList.Items {
			if it.ID == voteID {
				found = true
			}
		}
		s.check("votes.list_draft_contains", found, "items=%d", len(draftList.Items))
	}

	// 发布
	published, err := api.PublishVote(ctx, voteID)
	if s.expectOK("votes.publish", err) && published != nil {
		s.check("votes.publish_result", published.Vote.Status == "published" && strings.Contains(published.Vote.ShareURL, "/vote/") && published.Vote.LinkToken != "" && published.CanClose,
			"status=%q share=%q can_close=%v", published.Vote.Status, published.Vote.ShareURL, published.CanClose)
	}

	// 已发布仅元信息可改
	meta, err := api.UpdateVote(ctx, voteID, clientVotePayload{Description: evalStrPtr("发布后修改的描述")})
	if s.expectOK("votes.update_published_meta", err) && meta != nil {
		s.check("votes.update_published_meta_result", meta.Vote.Description == "发布后修改的描述" && meta.Vote.Status == "published" && len(meta.Options) == 3,
			"desc=%q options=%d", meta.Vote.Description, len(meta.Options))
	}

	// 结果
	results, err := api.VoteResults(ctx, voteID)
	if s.expectOK("votes.results", err) {
		_, hasResults := results["results"]
		_, hasTotal := results["total"]
		_, hasVote := results["vote"]
		s.check("votes.results_shape", hasResults && hasTotal && hasVote, "keys=%d", len(results))
	}

	// 导出 CSV（客户端未封装，此处直调真实 HTTP 验证）
	csvURL := fmt.Sprintf("%s/api/v1/client/votes/%d/export", s.base, voteID)
	st, hdr, body, err := evalRawRequest(api.token, http.MethodGet, csvURL, nil, "")
	if s.expectOK("votes.export_raw", err) {
		s.check("votes.export_csv", st == http.StatusOK && strings.Contains(strings.ToLower(hdr.Get("Content-Type")), "text/csv") &&
			strings.Contains(hdr.Get("Content-Disposition"), "attachment") && len(body) > 0,
			"status=%d content_type=%q disposition=%q bytes=%d", st, hdr.Get("Content-Type"), hdr.Get("Content-Disposition"), len(body))
	}

	// 关闭
	closed, err := api.CloseVote(ctx, voteID)
	if s.expectOK("votes.close", err) && closed != nil {
		s.check("votes.close_result", closed.Vote.Status == "ended", "status=%q", closed.Vote.Status)
	}
	_, err = api.CloseVote(ctx, voteID)
	s.expectAPIStatus("votes.close_twice_conflict", err, http.StatusConflict)
	_, err = api.UpdateVote(ctx, voteID, clientVotePayload{Title: evalStrPtr("已结束不可改")})
	s.expectAPIStatus("votes.update_ended_conflict", err, http.StatusConflict)

	// 删除
	s.expectOK("votes.delete", api.DeleteVote(ctx, voteID))
	_, err = api.GetVote(ctx, voteID)
	s.expectAPIStatus("votes.deleted_not_found", err, http.StatusNotFound)

	// 一步创建并发布
	direct, err := api.CreateVote(ctx, clientVotePayload{
		Title: evalStrPtr("E2E 直发投票 " + s.tag), Description: evalStrPtr("创建即发布"),
		Type: evalStrPtr("single"), Visibility: evalStrPtr("public"), VoterScope: evalStrPtr("anyone"),
		ShowResult: evalStrPtr("after_vote"), MaxChoices: evalIntPtr(1), AllowCustom: evalBoolPtr(false),
		QuotaLimit: evalIntPtr(0), Options: []string{"甲", "乙"}, Action: "publish",
	})
	if s.expectOK("votes.create_publish", err) && direct != nil {
		s.check("votes.create_publish_status", direct.Vote.Status == "published" && direct.Vote.ID > 0, "status=%q id=%d", direct.Vote.Status, direct.Vote.ID)
		s.expectOK("votes.create_publish_cleanup", api.DeleteVote(ctx, direct.Vote.ID))
	}

	// 草稿校验放宽：单项选择仅 1 个选项可以存草稿，但发布时被校验拒绝（400）
	badDraft, err := api.CreateVote(ctx, clientVotePayload{
		Title: evalStrPtr("E2E 非法投票 " + s.tag), Description: evalStrPtr("缺选项"),
		Type: evalStrPtr("single"), Visibility: evalStrPtr("public"), VoterScope: evalStrPtr("anyone"),
		ShowResult: evalStrPtr("after_vote"), MaxChoices: evalIntPtr(1), AllowCustom: evalBoolPtr(false),
		QuotaLimit: evalIntPtr(0), Options: []string{"只有一项"},
	})
	if s.expectOK("votes.draft_invalid_allowed", err) && badDraft != nil {
		s.check("votes.draft_invalid_is_draft", badDraft.Vote.Status == "draft" && badDraft.Vote.ID > 0,
			"status=%q id=%d", badDraft.Vote.Status, badDraft.Vote.ID)
		_, perr := api.PublishVote(ctx, badDraft.Vote.ID)
		s.expectAPIStatus("votes.publish_invalid_rejected", perr, http.StatusBadRequest)
	}
	// 创建即发布且结构非法：先落草稿再返回 400（draft_saved），不产生已发布投票
	_, err = api.CreateVote(ctx, clientVotePayload{
		Title: evalStrPtr("E2E 非法投票直发 " + s.tag), Description: evalStrPtr("缺选项直发"),
		Type: evalStrPtr("single"), Visibility: evalStrPtr("public"), VoterScope: evalStrPtr("anyone"),
		ShowResult: evalStrPtr("after_vote"), MaxChoices: evalIntPtr(1), AllowCustom: evalBoolPtr(false),
		QuotaLimit: evalIntPtr(0), Options: []string{"只有一项"}, Action: "publish",
	})
	s.expectAPIStatus("votes.create_publish_invalid_rejected", err, http.StatusBadRequest)

	// 清理上面两个未发布的非法草稿
	badDrafts, err := api.ListVotes(ctx, "draft", "", 50)
	if s.expectOK("votes.invalid_drafts_list", err) && badDrafts != nil {
		cleaned := 0
		for _, it := range badDrafts.Items {
			if strings.HasPrefix(it.Title, "E2E 非法投票") && strings.HasSuffix(it.Title, s.tag) {
				if s.expectOK("votes.invalid_draft_cleanup", api.DeleteVote(ctx, it.ID)) {
					cleaned++
				}
			}
		}
		s.check("votes.invalid_drafts_cleaned", cleaned == 2, "cleaned=%d", cleaned)
	}
}

func (s *evalSuite) testClientKeys(t *testing.T) {
	t.Helper()
	ctx := s.ctx

	// ownerA：列表 / 新建 / 使用 / 吊销单个（保留主密钥）
	keys, err := s.apiA.ListClientKeys(ctx)
	if s.expectOK("keys.list", err) && keys != nil {
		foundMain := false
		for _, it := range keys.Items {
			if it.DeviceName == "win-eval-main" {
				foundMain = true
			}
		}
		s.check("keys.list_main", foundMain && keys.Policy.LifetimeDays == 365 && keys.Policy.MaxActive == 10,
			"items=%d policy=%+v", len(keys.Items), keys.Policy)
	}

	created, err := s.apiA.CreateClientKey(ctx, "win-eval-second", s.ownerA.Password, "")
	if !s.expectOK("keys.create", err) || created == nil {
		return
	}
	s.check("keys.create_result", created.Token != "" && created.Device == "win-eval-second" && created.Version == 1 && strings.TrimRight(created.Server, "/") == s.base,
		"device=%q version=%d server=%q", created.Device, created.Version, created.Server)

	secondAPI := newClientAPI(&keyFile{Version: created.Version, Server: created.Server, Token: created.Token})
	if _, err := secondAPI.Profile(ctx); s.expectOK("keys.second_key_works", err) {
		s.check("keys.second_key_works", true, "")
	}

	keys2, err := s.apiA.ListClientKeys(ctx)
	var secondID uint
	if s.expectOK("keys.list_after_create", err) && keys2 != nil {
		for _, it := range keys2.Items {
			if it.DeviceName == "win-eval-second" {
				secondID = it.ID
			}
		}
		s.check("keys.list_after_create", secondID > 0 && len(keys2.Items) == 2, "items=%d second_id=%d", len(keys2.Items), secondID)
	}
	if secondID != 0 {
		s.expectOK("keys.revoke", s.apiA.RevokeClientKey(ctx, secondID))
		_, err = secondAPI.Profile(ctx)
		s.check("keys.revoked_key_401", errors.Is(err, errClientKeyInvalid), "err=%v", err)
	}
	if _, err := s.apiA.Profile(ctx); s.expectOK("keys.main_still_works", err) {
		s.check("keys.main_still_works", true, "")
	}

	// ownerC：新建第二把 + 批量吊销（主密钥一并失效）→ 网页重新登录补发密钥
	createdC, err := s.apiC.CreateClientKey(ctx, "win-eval-c2", s.ownerC.Password, "")
	if s.expectOK("keys.ownerC_create", err) && createdC != nil {
		apiC2 := newClientAPI(&keyFile{Version: createdC.Version, Server: createdC.Server, Token: createdC.Token})
		if _, err := apiC2.Profile(ctx); s.expectOK("keys.ownerC_second_works", err) {
			s.expectOK("keys.ownerC_revoke_all", s.apiC.RevokeAllClientKeys(ctx, s.ownerC.Password, ""))
			_, err1 := s.apiC.Profile(ctx)
			_, err2 := apiC2.Profile(ctx)
			s.check("keys.revoke_all_invalidates_all", errors.Is(err1, errClientKeyInvalid) && errors.Is(err2, errClientKeyInvalid),
				"main_err=%v second_err=%v", err1, err2)
		}
	}
	s.expectOK("keys.ownerC_web_session_still_valid", s.webC.ensureLoggedIn("/user/profile", s.ownerC.Email, s.ownerC.Password))
	newKeyC, err := evalWebCreateKey(s.webC, s.ownerC.Password, "win-eval-c3")
	if s.expectOK("keys.ownerC_reissue_via_web", err) {
		s.apiC = newClientAPI(&keyFile{Version: 1, Server: s.base, Token: newKeyC})
		if _, err := s.apiC.Profile(ctx); s.expectOK("keys.ownerC_new_key_works", err) {
			s.check("keys.ownerC_new_key_works", true, "")
		}
	}
}

func (s *evalSuite) testTOTPAndPassword(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiB
	u := s.ownerB

	// TOTP Setup
	secret, uri, err := api.TOTPSetup(ctx, u.Password, "")
	if !s.expectOK("totp.setup", err) {
		return
	}
	s.check("totp.setup_result", secret != "" && strings.HasPrefix(uri, "otpauth://totp/") && strings.Contains(uri, "secret="+secret) && strings.Contains(uri, u.Domain),
		"secret_len=%d uri=%q", len(secret), uri)
	st, err := api.GetSettings(ctx)
	if s.expectOK("totp.settings_pending", err) && st != nil {
		s.check("totp.pending_state", st.Security.TOTPPending && !st.Security.TOTPEnabled, "pending=%v enabled=%v", st.Security.TOTPPending, st.Security.TOTPEnabled)
	}
	// 未开启前再次 setup：服务端允许重新生成并覆盖 pending 密钥（旧密钥随即失效）
	secret2, _, err := api.TOTPSetup(ctx, u.Password, "")
	if s.expectOK("totp.setup_pending_regenerate", err) {
		s.check("totp.setup_new_secret", secret2 != "" && secret2 != secret, "old_len=%d new_len=%d", len(secret), len(secret2))
		if secret2 != "" {
			secret = secret2
		}
	}

	// Enable
	code := evalTOTPCode(secret)
	codes, err := api.TOTPEnable(ctx, code)
	if s.expectOK("totp.enable", err) {
		s.check("totp.enable_recovery_codes", len(codes) > 0 && codes[0] != "", "codes=%d", len(codes))
	}
	st2, err := api.GetSettings(ctx)
	if s.expectOK("totp.settings_enabled", err) && st2 != nil {
		s.check("totp.enabled_state", st2.Security.TOTPEnabled && !st2.Security.TOTPPending, "enabled=%v pending=%v", st2.Security.TOTPEnabled, st2.Security.TOTPPending)
	}
	// 已开启：setup 409 拒绝覆盖；enable 幂等返回且不再下发恢复码
	_, _, err = api.TOTPSetup(ctx, u.Password, "")
	s.expectAPIStatus("totp.setup_conflict_when_enabled", err, http.StatusConflict)
	dupCodes, err := api.TOTPEnable(ctx, evalTOTPCode(secret))
	if s.expectOK("totp.enable_idempotent", err) {
		s.check("totp.enable_idempotent_no_codes", len(dupCodes) == 0, "codes=%d", len(dupCodes))
	}

	// 未封装端点：恢复码重新生成（直调 HTTP，同时验证错误码 403）
	regenURL := s.base + "/api/v1/client/settings/totp/recovery-codes/regenerate"
	body, _ := json.Marshal(map[string]string{"code": evalTOTPCode(secret)})
	status, _, raw, err := evalRawRequest(api.token, http.MethodPost, regenURL, strings.NewReader(string(body)), "application/json")
	if s.expectOK("totp.regenerate_raw", err) {
		var out struct {
			OK            bool     `json:"ok"`
			RecoveryCodes []string `json:"recovery_codes"`
		}
		_ = json.Unmarshal(raw, &out)
		s.check("totp.regenerate_codes", status == http.StatusOK && out.OK && len(out.RecoveryCodes) > 0,
			"status=%d codes=%d body=%s", status, len(out.RecoveryCodes), evalSnippet(raw))
	}
	badBody, _ := json.Marshal(map[string]string{"code": "000000"})
	status, _, raw, err = evalRawRequest(api.token, http.MethodPost, regenURL, strings.NewReader(string(badBody)), "application/json")
	s.check("totp.regenerate_wrong_code_403", err == nil && status == http.StatusForbidden, "status=%d body=%s", status, evalSnippet(raw))

	// Disable：错误码 403，正确码成功
	err = api.TOTPDisable(ctx, "000000")
	s.expectAPIStatus("totp.disable_wrong_code", err, http.StatusForbidden)
	err = api.TOTPDisable(ctx, evalTOTPCode(secret))
	s.expectOK("totp.disable", err)
	st3, err := api.GetSettings(ctx)
	if s.expectOK("totp.settings_disabled", err) && st3 != nil {
		s.check("totp.disabled_state", !st3.Security.TOTPEnabled && !st3.Security.TOTPPending, "enabled=%v pending=%v", st3.Security.TOTPEnabled, st3.Security.TOTPPending)
	}

	// 改密：旧密码错误 403 → 正确改密 → 旧密钥立即失效 → 新密码重新登录并补发密钥
	newPassword := "NewEvalPass654321"
	err = api.ChangePassword(ctx, "WrongOldPass1", newPassword, "")
	s.expectAPIStatus("password.wrong_old_rejected", err, http.StatusForbidden)
	err = api.ChangePassword(ctx, u.Password, "short", "")
	s.expectAPIStatus("password.too_short_rejected", err, http.StatusBadRequest)
	err = api.ChangePassword(ctx, u.Password, newPassword, "")
	s.expectOK("password.change", err)
	_, err = api.Profile(ctx)
	s.check("password.old_key_invalid", errors.Is(err, errClientKeyInvalid), "err=%v", err)

	// 旧密码登录失败、新密码登录成功
	failSess := newEvalWebSession(s.base)
	err = evalLogin(failSess, u.Email, u.Password)
	s.check("password.old_password_login_fails", err != nil, "err=%v", err)
	newSess := newEvalWebSession(s.base)
	err = evalLogin(newSess, u.Email, newPassword)
	if s.expectOK("password.new_password_login", err) {
		newKey, err := evalWebCreateKey(newSess, newPassword, "win-eval-b-new")
		if s.expectOK("password.new_key", err) {
			s.apiB = newClientAPI(&keyFile{Version: 1, Server: s.base, Token: newKey})
			if _, err := s.apiB.Profile(ctx); s.expectOK("password.new_key_works", err) {
				s.check("password.new_key_works", true, "")
			}
		}
	}
	s.ownerB.Password = newPassword
}

func (s *evalSuite) testDeactivate(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	api := s.apiC
	u := s.ownerC

	// 密码错误拒绝
	err := api.Deactivate(ctx, "WrongPass123", "")
	if err == nil {
		s.check("deactivate.wrong_password_rejected", false, "expected error")
	} else {
		var ae *apiError
		ok := errors.As(err, &ae) && ae.Status == http.StatusForbidden
		s.check("deactivate.wrong_password_rejected", ok, "err=%v", err)
	}

	err = api.Deactivate(ctx, u.Password, "")
	if !s.expectOK("deactivate.ok", err) {
		return
	}
	_, err = api.Profile(ctx)
	s.check("deactivate.key_invalid_after", errors.Is(err, errClientKeyInvalid), "err=%v", err)

	failLogin := newEvalWebSession(s.base)
	err = evalLogin(failLogin, u.Email, u.Password)
	s.check("deactivate.login_blocked", err != nil, "err=%v", err)

	// 停用后原邮箱再次注册：防枚举口径下与成功流程不可区分（注册响应不报错），但账号不会恢复可登录
	regSess := newEvalWebSession(s.base)
	if csrf, cerr := regSess.csrfFrom("/register"); cerr == nil {
		if tok, terr := regSess.mathToken("/register"); terr == nil {
			form := url.Values{
				"email": {u.Email}, "domain": {u.Domain}, "name": {"EvalWin-again"},
				"password": {"EvalPass123456"}, "repeat_password": {"EvalPass123456"},
				"g-recaptcha-response": {tok}, "language": {"zh-CN"}, "agree_rules": {"1"}, "_csrf": {csrf},
			}
			status, hdr, raw, rerr := regSess.request(http.MethodPost, "/register", form, "/register")
			s.check("deactivate.reregister_response_nondistinguishable", rerr == nil && status < 500,
				"status=%d loc=%s body=%s", status, hdr.Get("Location"), evalSnippet(raw))
			err := evalLogin(newEvalWebSession(s.base), u.Email, "EvalPass123456")
			s.check("deactivate.reregister_not_active", err != nil, "err=%v", err)
		} else {
			s.check("deactivate.reregister_response_nondistinguishable", false, "captcha err=%v", terr)
		}
	} else {
		s.check("deactivate.reregister_response_nondistinguishable", false, "csrf err=%v", cerr)
	}
}

func (s *evalSuite) testScan(t *testing.T) {
	t.Helper()
	ctx := s.ctx

	// 发起扫码
	start, err := startScan(ctx, s.base, "win-eval-scan")
	if !s.expectOK("scan.start", err) || start == nil {
		return
	}
	s.check("scan.start_result", start.Code != "" && start.URL == s.base+"/client/scan/"+start.Code && start.ExpiresIn > 0 && start.QRPng != "",
		"code_len=%d url=%q expires=%d", len(start.Code), start.URL, start.ExpiresIn)
	if rawQR, derr := evalDecodeBase64(start.QRPng); derr != nil {
		s.check("scan.qr_png", false, "base64 err=%v", derr)
	} else {
		s.check("scan.qr_png", len(rawQR) > 8 && string(rawQR[:4]) == "\x89PNG", "bytes=%d", len(rawQR))
	}

	// 未确认前轮询 → pending
	st, k, err := pollScan(ctx, s.base, start.Code)
	if s.expectOK("scan.poll_pending", err) {
		s.check("scan.poll_pending_result", st == "pending" && k == nil, "status=%q", st)
	}

	// 网页端登录用户确认授权（密码验证）
	if err := s.webA.ensureLoggedIn("/user/profile", s.ownerA.Email, s.ownerA.Password); err != nil {
		s.check("scan.web_approve", false, "web login err=%v", err)
		return
	}
	// 错误密码不应确认成功
	if err := evalWebScanAction(s.webA, start.Code, "approve", "WrongPass123"); err != nil {
		stWrong, kWrong, _ := pollScan(ctx, s.base, start.Code)
		s.check("scan.approve_wrong_password_stays_pending", stWrong == "pending" && kWrong == nil, "status=%q", stWrong)
	}
	if err := evalWebScanAction(s.webA, start.Code, "approve", s.ownerA.Password); err != nil {
		s.check("scan.web_approve", false, "err=%v", err)
	} else {
		s.check("scan.web_approve", true, "")
	}

	// 客户端轮询领取密钥
	st2, key, err := pollScan(ctx, s.base, start.Code)
	if s.expectOK("scan.poll_approved", err) {
		s.check("scan.poll_approved_result", st2 == "approved" && key != nil, "status=%q key=%v", st2, key != nil)
		if key != nil {
			s.check("scan.key_fields", key.Version == 1 && key.Server == s.base && key.Token != "" && key.Device == "win-eval-scan",
				"version=%d server=%q device=%q token_len=%d", key.Version, key.Server, key.Device, len(key.Token))
			scanAPI := newClientAPI(key)
			if _, err := scanAPI.Profile(ctx); s.expectOK("scan.key_works_for_api", err) {
				s.check("scan.key_works_for_api", true, "")
			}
			keys, err := scanAPI.ListClientKeys(ctx)
			if s.expectOK("scan.key_visible_in_list", err) && keys != nil {
				found := false
				for _, it := range keys.Items {
					if it.DeviceName == "win-eval-scan" {
						found = true
					}
				}
				s.check("scan.key_visible_in_list", found, "items=%d", len(keys.Items))
			}
		}
	}

	// 二次轮询：密钥一次性下发，已领取
	st3, k3, err := pollScan(ctx, s.base, start.Code)
	if s.expectOK("scan.poll_consumed", err) {
		s.check("scan.poll_consumed_result", st3 == "consumed" && k3 == nil, "status=%q", st3)
	}

	// 拒绝授权流程
	start2, err := startScan(ctx, s.base, "win-eval-reject")
	if s.expectOK("scan.start_reject", err) && start2 != nil {
		if err := evalWebScanAction(s.webA, start2.Code, "reject", s.ownerA.Password); err != nil {
			s.check("scan.web_reject", false, "err=%v", err)
		} else {
			s.check("scan.web_reject", true, "")
		}
		stR, kR, err := pollScan(ctx, s.base, start2.Code)
		if s.expectOK("scan.poll_rejected", err) {
			s.check("scan.poll_rejected_result", stR == "rejected" && kR == nil, "status=%q", stR)
		}
	}

	// 无效授权码
	stI, kI, err := pollScan(ctx, s.base, "nonexistent-code-"+s.tag)
	if s.expectOK("scan.poll_invalid", err) {
		s.check("scan.poll_invalid_result", stI == "invalid" && kI == nil, "status=%q", stI)
	}
}

func evalDecodeBase64(raw string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(raw)
}

func (s *evalSuite) testNotifications(t *testing.T) {
	t.Helper()
	ctx := s.ctx
	domain := s.ownerA.Domain
	api := s.apiA

	// 1. SSE 直连：建立流后触发新提问，应收到事件且 ID/摘要正确
	streamCtx, cancel := context.WithCancel(ctx)
	// 显式 Last-Event-ID: 0 现在表示「空基线，请补发所有更新」；直接流测试先用
	// 一次基线读取当前最新 ID，避免把建流前的历史提问当成新通知读出来。
	sseBaseline, baselineErr := pollClientNotifications(ctx, s.base, api.token, nil)
	sseLastID := uint(0)
	if baselineErr == nil && sseBaseline != nil {
		sseLastID = sseBaseline.LatestID
	}
	resp, err := openNotificationStream(streamCtx, s.base, api.token, sseLastID)
	if !s.expectOK("notify.sse_open", err) || resp == nil {
		cancel()
		t.Fatalf("无法建立 SSE 连接，后续通知用例跳过：%v", err)
	}
	s.check("notify.sse_headers", resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"),
		"status=%d content_type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))

	q5Sess := newEvalWebSession(s.base)
	q5, _, err := evalAsk(q5Sess, domain, "EVALSSE"+s.tag+" 第一条", false, false)
	if err != nil || q5 == nil {
		cancel()
		_ = resp.Body.Close()
		s.check("notify.sse_ask", false, "err=%v", err)
		t.Fatalf("无法创建 SSE 触发提问：%v", err)
	}
	frame, err := evalReadSSEFrame(resp, 15*time.Second)
	if s.expectOK("notify.sse_frame", err) {
		var summary clientNotificationSummary
		if uerr := json.Unmarshal([]byte(frame.data), &summary); uerr != nil {
			s.check("notify.sse_frame_json", false, "unmarshal err=%v data=%s", uerr, evalSnippet([]byte(frame.data)))
		} else {
			s.check("notify.sse_frame_content", summary.Count >= 1 && summary.Latest != nil && summary.Latest.ID == q5.ID &&
				strings.Contains(summary.Latest.Content, "EVALSSE"+s.tag) && summary.Latest.Link != "",
				"frame_id=%d summary=%+v", frame.id, summary)
			s.check("notify.sse_frame_id", frame.id == q5.ID, "frame_id=%d qid=%d", frame.id, q5.ID)
		}
	}
	cancel()
	_ = resp.Body.Close()

	// 2. Last-Event-ID 断线重连：携带上次事件 ID 重连后只推送更新的提问
	q6Sess := newEvalWebSession(s.base)
	q6, _, err := evalAsk(q6Sess, domain, "EVALSSE"+s.tag+" 第二条", false, false)
	if err != nil || q6 == nil {
		s.check("notify.sse_ask_second", false, "err=%v", err)
		t.Fatalf("无法创建第二条 SSE 触发提问：%v", err)
	}
	reCtx, reCancel := context.WithCancel(ctx)
	resp2, err := openNotificationStream(reCtx, s.base, api.token, q5.ID)
	if s.expectOK("notify.sse_reconnect", err) && resp2 != nil {
		frame2, err := evalReadSSEFrame(resp2, 15*time.Second)
		if s.expectOK("notify.sse_reconnect_frame", err) {
			var summary2 clientNotificationSummary
			if uerr := json.Unmarshal([]byte(frame2.data), &summary2); uerr != nil {
				s.check("notify.sse_reconnect_json", false, "err=%v data=%s", uerr, evalSnippet([]byte(frame2.data)))
			} else {
				s.check("notify.sse_last_event_id", summary2.Latest != nil && summary2.Latest.ID == q6.ID && summary2.Latest.ID > q5.ID &&
					strings.Contains(summary2.Latest.Content, "第二条"),
					"frame_id=%d summary=%+v", frame2.id, summary2)
			}
		}
		reCancel()
		_ = resp2.Body.Close()
	} else {
		reCancel()
	}

	// 3. 轮询兜底端点
	baseSummary, err := pollClientNotifications(ctx, s.base, api.token, nil)
	if s.expectOK("notify.poll_baseline", err) && baseSummary != nil {
		s.check("notify.poll_baseline_latest", baseSummary.LatestID >= q6.ID, "latest_id=%d q6=%d", baseSummary.LatestID, q6.ID)
	}
	after := q5.ID
	afterSummary, err := pollClientNotifications(ctx, s.base, api.token, &after)
	if s.expectOK("notify.poll_after", err) && afterSummary != nil {
		s.check("notify.poll_after_new", afterSummary.Count >= 1 && afterSummary.Latest != nil && afterSummary.Latest.ID == q6.ID,
			"summary=%+v", *afterSummary)
	}
	_, err = pollClientNotifications(ctx, s.base, "tbk_invalid_0000000000000000000000000000000000000000000000000000", nil)
	s.check("notify.poll_invalid_key", errors.Is(err, errClientKeyInvalid), "err=%v", err)
	_, err = openNotificationStream(ctx, s.base, "tbk_invalid_0000000000000000000000000000000000000000000000000000", 0)
	s.check("notify.sse_invalid_key", errors.Is(err, errClientKeyInvalid), "err=%v", err)

	// 4. 客户端通知轮询器（真实 SSE 优先）：维护基线并在新提问时推进 lastID
	keyPath := filepath.Join(t.TempDir(), "client.key")
	mgr := newProfileManager(keyPath)
	if err := mgr.AddProfile(&keyFile{Version: 1, ID: "p-eval", Server: s.base, Token: api.token}); err != nil {
		s.check("notify.poller_manager", false, "add profile err=%v", err)
		return
	}
	p := startNotificationPollerWithHook(mgr, nil)
	defer p.Stop()
	// 等基线建立（SSE 首连会跑一次基线轮询）
	deadline := time.Now().Add(15 * time.Second)
	baselineOK := false
	for time.Now().Before(deadline) {
		if st, ok := p.getState("p-eval"); ok && st.initialized && st.lastID >= q6.ID {
			baselineOK = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.check("notify.poller_baseline", baselineOK, "state=%+v", func() interface{} {
		st, _ := p.getState("p-eval")
		return st
	}())

	q7Sess := newEvalWebSession(s.base)
	q7, _, err := evalAsk(q7Sess, domain, "EVALSSE"+s.tag+" 第三条", false, false)
	if err != nil || q7 == nil {
		s.check("notify.poller_trigger_ask", false, "err=%v", err)
	} else {
		s.check("notify.poller_trigger_ask", true, "id=%d", q7.ID)
		deadline = time.Now().Add(15 * time.Second)
		advanced := false
		for time.Now().Before(deadline) {
			if st, _ := p.getState("p-eval"); st.lastID >= q7.ID {
				advanced = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		s.check("notify.poller_advances_state", advanced, "q7=%d", q7.ID)
	}

	// 5. 失效密钥：轮询器收到 401 后清理本机失效密钥并触发回调
	badPath := filepath.Join(t.TempDir(), "client-bad.key")
	badMgr := newProfileManager(badPath)
	if err := badMgr.AddProfile(&keyFile{Version: 1, ID: "p-bad", Server: s.base, Token: "tbk_invalid_0000000000000000000000000000000000000000000000000000"}); err != nil {
		s.check("notify.poller_invalid_key", false, "add bad profile err=%v", err)
		return
	}
	hookCh := make(chan struct{}, 1)
	p2 := startNotificationPollerWithHook(badMgr, func() {
		select {
		case hookCh <- struct{}{}:
		default:
		}
	})
	defer p2.Stop()
	hookOK := false
	select {
	case <-hookCh:
		hookOK = true
	case <-time.After(15 * time.Second):
	}
	remaining, _ := badMgr.Active()
	s.check("notify.poller_invalid_key_hook", hookOK, "")
	s.check("notify.poller_invalid_key_removed", remaining == nil, "active=%+v", remaining)
}
