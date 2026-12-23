package main

import (
	"testing"
	"time"
)

func TestNotificationActionMemory(t *testing.T) {
	p := &notificationPoller{states: map[string]notificationState{}}
	key := &keyFile{Server: "https://example.test/", Token: "tbk_secret"}
	summary := &clientNotificationSummary{
		LatestID: 9,
		Count:    2,
		Latest:   &clientNotificationItem{ID: 7, Content: "新提问", Link: "/_/demo/7"},
	}
	p.notifyAndAdvance(key, "profile", summary, notificationState{})
	act := p.latestAction()
	if act == nil {
		t.Fatal("latest action was not saved")
	}
	if act.QuestionID != 7 || act.Server != key.Server || act.Token != key.Token {
		t.Fatalf("unexpected action: %+v", act)
	}
	if act.Target != "https://example.test/_/demo/7" {
		t.Fatalf("target=%q", act.Target)
	}
	if st, _ := p.getState("profile"); st.lastID != 9 || !st.initialized {
		t.Fatalf("state not advanced: %+v", st)
	}
	// 返回的是副本，调用方不能反向修改 poller 的内部状态。
	act.QuestionID = 99
	if got := p.latestAction().QuestionID; got != 7 {
		t.Fatalf("latestAction returned shared state, got %d", got)
	}
}

func TestLocalBackupFileName(t *testing.T) {
	got := defaultBackupFileName(time.Date(2026, 12, 23, 9, 15, 0, 0, time.Local))
	if got != "tamabox-backup-20261223-091500.json" {
		t.Fatalf("filename=%q", got)
	}
}
