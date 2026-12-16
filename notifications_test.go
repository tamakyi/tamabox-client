package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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
