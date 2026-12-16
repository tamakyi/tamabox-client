package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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
