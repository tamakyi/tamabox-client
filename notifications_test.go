package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPollClientNotifications(t *testing.T) {
	var sawAfter bool
	var gotToken, gotAfter string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/client/notifications" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		gotToken = r.PostFormValue("token")
		gotAfter = r.PostFormValue("after")
		_, sawAfter = r.PostForm["after"]
		w.Header().Set("Content-Type", "application/json")
		if !sawAfter {
			_, _ = w.Write([]byte(`{"latest_id":5,"count":0}`))
			return
		}
		_, _ = w.Write([]byte(`{"latest_id":7,"count":2,"latest":{"id":7,"content":"新提问","is_private":false,"link":"/_/tester/7"}}`))
	}))
	defer srv.Close()

	// 首次基线请求不带 after。
	summary, err := pollClientNotifications(context.Background(), srv.URL, "tbk_token", nil)
	if err != nil {
		t.Fatalf("baseline poll: %v", err)
	}
	if sawAfter || summary.LatestID != 5 || gotToken != "tbk_token" {
		t.Fatalf("baseline result: sawAfter=%v summary=%+v token=%q", sawAfter, summary, gotToken)
	}

	// 带基线（含 0）请求新提问。
	after := uint(0)
	summary, err = pollClientNotifications(context.Background(), srv.URL, "tbk_token", &after)
	if err != nil {
		t.Fatalf("poll after: %v", err)
	}
	if !sawAfter || gotAfter != "0" || summary.Count != 2 || summary.Latest == nil || summary.Latest.ID != 7 {
		t.Fatalf("after result: sawAfter=%v gotAfter=%q summary=%+v", sawAfter, gotAfter, summary)
	}
}

func TestPollClientNotificationsUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := pollClientNotifications(context.Background(), srv.URL, "tbk_invalid", nil)
	if !errors.Is(err, errClientKeyInvalid) {
		t.Fatalf("401 应返回 errClientKeyInvalid，实际 %v", err)
	}

	// 非 401 错误不能被误判为密钥失效，否则一次网络抖动就会误删用户密钥。
	srvBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvBad.Close()
	_, err = pollClientNotifications(context.Background(), srvBad.URL, "tbk_x", nil)
	if errors.Is(err, errClientKeyInvalid) {
		t.Fatal("503 不应被判为密钥失效")
	}
}

func TestNotificationPollerInvalidKeyResetsState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.key")
	mgr := newProfileManager(path)
	if err := mgr.AddProfile(&keyFile{Version: 1, Server: "https://box.example.com", Token: "tbk_old", ID: "p-old"}); err != nil {
		t.Fatal(err)
	}
	p := &notificationPoller{
		manager: mgr,
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
		states:  map[string]notificationState{"p-old": {initialized: true, lastID: 42}},
	}

	p.handleInvalidKey("p-old")

	if k, _ := mgr.Active(); k != nil {
		t.Fatalf("失效密钥应被重置，仍存在 active=%+v", k)
	}
	p.mu.Lock()
	_, stillTracked := p.states["p-old"]
	p.mu.Unlock()
	if stillTracked {
		t.Fatal("失效 profile 的轮询基线应被清除")
	}
}

func TestShouldReleaseSingleInstance(t *testing.T) {
	noop := func() {}
	cases := []struct {
		name    string
		release func()
		already bool
		err     error
		want    bool
	}{
		{"首个实例", noop, false, nil, true},
		{"已有实例返回nil release", nil, true, nil, false},
		{"出错返回nil release", nil, false, errors.New("x"), false},
		{"already但意外带release", noop, true, nil, false},
	}
	for _, c := range cases {
		if got := shouldReleaseSingleInstance(c.release, c.already, c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestFormatQuestionNotification(t *testing.T) {
	single := &clientNotificationSummary{
		Count:  1,
		Latest: &clientNotificationItem{ID: 7, Content: "你好", IsPrivate: false},
	}
	title, body := formatQuestionNotification(single)
	if !strings.Contains(title, "收到新提问") || body != "你好" {
		t.Fatalf("single notification = %q / %q", title, body)
	}

	private := &clientNotificationSummary{
		Count:  1,
		Latest: &clientNotificationItem{ID: 8, Content: "悄悄话", IsPrivate: true},
	}
	title, body = formatQuestionNotification(private)
	if !strings.Contains(title, "私密") || body != "悄悄话" {
		t.Fatalf("private notification = %q / %q", title, body)
	}

	multi := &clientNotificationSummary{
		Count:  3,
		Latest: &clientNotificationItem{ID: 9, Content: "最新", IsPrivate: false},
	}
	title, body = formatQuestionNotification(multi)
	if !strings.Contains(title, "3 条") || !strings.Contains(body, "最新") {
		t.Fatalf("multi notification = %q / %q", title, body)
	}
}

func TestExternalLinksJSMarksDesktopClient(t *testing.T) {
	if !strings.Contains(externalLinksJS, "window.__tbDesktopClient = true") {
		t.Fatal("注入脚本应标记桌面客户端，避免网页端重复弹通知/显示铃铛")
	}
}

func TestOpenNotificationStreamSendsTokenInHeader(t *testing.T) {
	var gotAuth, gotLastID, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotLastID = r.Header.Get("Last-Event-ID")
		if r.URL.RawQuery != "" {
			t.Errorf("设备密钥不应出现在 URL，实际 query=%q", r.URL.RawQuery)
		}
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("缺少 SSE Accept 头")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(": keepalive\n\n"))
	}))
	defer srv.Close()

	resp, err := openNotificationStream(context.Background(), srv.URL+"/", "tbk_abc123", 42)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()
	if gotPath != "/api/v1/client/notifications/stream" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer tbk_abc123" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotLastID != "42" {
		t.Fatalf("Last-Event-ID = %q", gotLastID)
	}
}

func TestOpenNotificationStreamLastIDZeroOmitted(t *testing.T) {
	var present bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present = r.Header["Last-Event-Id"]
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	resp, err := openNotificationStream(context.Background(), srv.URL, "tbk_x", 0)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if present {
		t.Fatal("lastID=0 不应发送 Last-Event-ID（服务端不补发历史）")
	}
}

func TestOpenNotificationStreamUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := openNotificationStream(context.Background(), srv.URL, "tbk_invalid", 0)
	if !errors.Is(err, errClientKeyInvalid) {
		t.Fatalf("401 应返回 errClientKeyInvalid，实际 %v", err)
	}

	srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv503.Close()
	_, err = openNotificationStream(context.Background(), srv503.URL, "tbk_x", 0)
	if errors.Is(err, errClientKeyInvalid) {
		t.Fatal("503 不应被判为密钥失效")
	}
	if err == nil {
		t.Fatal("503 应返回错误以触发降级轮询")
	}
}

func TestIterSSEFrames(t *testing.T) {
	stream := ": keepalive\n\n" +
		"id: 7\ndata: {\"latest_id\":7,\"count\":2,\"latest\":{\"id\":7}}\n\n" +
		"id: 8\ndata: {\"latest_id\":8,\"count\":1,\"latest\":{\"id\":8}}\n\n" +
		"id: 9\ndata: line1\ndata: line2\n\n"
	scanner := bufio.NewScanner(strings.NewReader(stream))
	var frames []sseFrame
	if err := iterSSEFrames(scanner, func(f sseFrame) { frames = append(frames, f) }); err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 {
		t.Fatalf("期望 3 帧（心跳不算），实际 %d: %+v", len(frames), frames)
	}
	if frames[0].id != 7 || !strings.Contains(frames[0].data, `"count":2`) {
		t.Fatalf("第一帧解析错误: %+v", frames[0])
	}
	if frames[2].data != "line1\nline2" {
		t.Fatalf("多行 data 应合并，实际 %q", frames[2].data)
	}
}

func TestNotificationProfileKey(t *testing.T) {
	withID := &keyFile{ID: "p1", Server: "https://a.example", Token: "tbk_a"}
	if got := notificationProfileKey(withID); got != "p1" {
		t.Fatalf("有 ID 时应返回 ID，实际 %q", got)
	}
	noID := &keyFile{Server: "https://b.example", Token: "tbk_b"}
	if got := notificationProfileKey(noID); got != "https://b.example|tbk_b" {
		t.Fatalf("无 ID 时应回退到 server|token，实际 %q", got)
	}
}

func TestNotifyAndAdvanceUsesServerLink(t *testing.T) {
	key := &keyFile{Server: "https://box.example/", Token: "tbk_x"}
	p := &notificationPoller{states: map[string]notificationState{}}
	summary := &clientNotificationSummary{
		LatestID: 7,
		Count:    1,
		Latest:   &clientNotificationItem{ID: 7, Content: "你好", Link: "/_/tester/7"},
	}
	p.notifyAndAdvance(key, "p1", summary, notificationState{initialized: true, lastID: 3})
	st, _ := p.getState("p1")
	if !st.initialized || st.lastID != 7 {
		t.Fatalf("基线应推进到 7，实际 %+v", st)
	}
}

func testPoller(t *testing.T, serverURL, token string) *notificationPoller {
	t.Helper()
	mgr := newProfileManager(filepath.Join(t.TempDir(), "client.key"))
	if err := mgr.AddProfile(&keyFile{Version: 1, Server: serverURL, Token: token, ID: "p-test"}); err != nil {
		t.Fatalf("AddProfile: %v", err)
	}
	p := &notificationPoller{
		manager:       mgr,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		states:        make(map[string]notificationState),
		pollInterval:  15 * time.Millisecond,
		reconnectBase: 40 * time.Millisecond,
		reconnectMax:  120 * time.Millisecond,
	}
	go p.run()
	return p
}

func stopPoller(t *testing.T, p *notificationPoller) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Stop 超时：主循环可能卡在热循环或长连接未取消")
	}
}

func waitPollerState(t *testing.T, p *notificationPoller, key string, cond func(notificationState) bool, timeout time.Duration) notificationState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var st notificationState
	for time.Now().Before(deadline) {
		st, _ = p.getState(key)
		if cond(st) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待轮询状态超时，当前 %+v", st)
	return st
}

func notificationPollHandler(token string, latest *uint64, pollReqs *int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		if r.PostFormValue("token") != token {
			http.Error(w, "invalid", http.StatusUnauthorized)
			return
		}
		if pollReqs != nil {
			atomic.AddInt64(pollReqs, 1)
		}
		cur := atomic.LoadUint64(latest)
		w.Header().Set("Content-Type", "application/json")
		after := r.PostFormValue("after")
		if after == "" {
			fmt.Fprintf(w, `{"latest_id":%d,"count":0}`, cur)
			return
		}
		base, _ := strconv.ParseUint(after, 10, 64)
		if cur > base {
			fmt.Fprintf(w, `{"latest_id":%d,"count":1,"latest":{"id":%d,"content":"new question","is_private":false,"link":"/_/tester/%d"}}`, cur, cur, cur)
			return
		}
		fmt.Fprintf(w, `{"latest_id":%d,"count":0}`, cur)
	}
}

func TestPollerFallsBackAndDoesNotHotLoopWhenSSEUnavailable(t *testing.T) {
	var streamReqs, pollReqs int64
	var latest uint64 = 5
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&streamReqs, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, &pollReqs))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_ok")
	defer stopPoller(t, p)

	st := waitPollerState(t, p, "p-test", func(s notificationState) bool { return s.initialized }, time.Second)
	if st.lastID != 5 {
		t.Fatalf("降级轮询基线应为 5，实际 %+v", st)
	}
	time.Sleep(200 * time.Millisecond)
	if got := atomic.LoadInt64(&streamReqs); got == 0 || got > 50 {
		t.Fatalf("SSE 503 时请求数异常（0=未重试，>50=热循环）: %d 次/200ms", got)
	}
	if atomic.LoadInt64(&pollReqs) == 0 {
		t.Fatal("SSE 不可用时应进入降级轮询")
	}

	atomic.StoreUint64(&latest, 6)
	waitPollerState(t, p, "p-test", func(s notificationState) bool { return s.initialized && s.lastID == 6 }, time.Second)
	stopPoller(t, p)
}

func TestPollerResetsInvalidKeyWithoutHotLoop(t *testing.T) {
	var streamReqs, pollReqs int64
	var latest uint64 = 5
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&streamReqs, 1)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, &pollReqs))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_invalid")
	defer stopPoller(t, p)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if k, _ := p.manager.Active(); k == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if k, _ := p.manager.Active(); k != nil {
		t.Fatalf("401 后应重置本地密钥，仍存在 active=%+v", k)
	}
	p.mu.Lock()
	_, tracked := p.states["p-test"]
	p.mu.Unlock()
	if tracked {
		t.Fatal("401 后应清除该 profile 的轮询基线")
	}

	time.Sleep(150 * time.Millisecond)
	if got := atomic.LoadInt64(&streamReqs); got > 2 {
		t.Fatalf("401 后仍热循环请求 SSE: %d 次", got)
	}
	if got := atomic.LoadInt64(&pollReqs); got > 1 {
		t.Fatalf("401 后不应继续轮询: %d 次", got)
	}
	stopPoller(t, p)
}

func TestPollerReconnectsSSEAfterDisconnect(t *testing.T) {
	var streamReqs int64
	var latest uint64 = 5
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt64(&streamReqs, 1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, nil))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_ok")
	defer stopPoller(t, p)
	waitPollerState(t, p, "p-test", func(s notificationState) bool { return s.initialized }, time.Second)

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if atomic.LoadInt64(&streamReqs) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt64(&streamReqs); got < 2 {
		t.Fatalf("SSE 不可用后应按退避重试，实际仅 %d 次请求", got)
	}
	stopPoller(t, p)
}

func TestPollerStopClosesActiveSSE(t *testing.T) {
	opened := make(chan struct{}, 1)
	var latest uint64 = 5
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case opened <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, nil))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_ok")
	defer stopPoller(t, p)
	select {
	case <-opened:
	case <-time.After(time.Second):
		t.Fatal("SSE 未建立")
	}
	waitPollerState(t, p, "p-test", func(s notificationState) bool { return s.initialized }, time.Second)

	start := time.Now()
	stopPoller(t, p)
	if elapsed := time.Since(start); elapsed > 700*time.Millisecond {
		t.Fatalf("Stop 应快速取消长连接，实际耗时 %v", elapsed)
	}
}

func TestPollerStopRightAfterStart(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	var latest uint64 = 5
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, nil))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for i := 0; i < 10; i++ {
		p := testPoller(t, srv.URL, "tbk_ok")
		stopPoller(t, p)
	}
}
