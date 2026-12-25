package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestIterSSEFramesIdleWatchdogResetsOnHeartbeat(t *testing.T) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- iterSSEFramesWithIdleTimeout(context.Background(), pr, 45*time.Millisecond, func(sseFrame) {})
	}()
	// 连续心跳（无任何 data）超过单个 idle 周期，watchdog 不能被误触发。
	for i := 0; i < 7; i++ {
		if _, err := pw.Write([]byte(": keepalive\n\n")); err != nil {
			t.Fatalf("write heartbeat: %v", err)
		}
		select {
		case err := <-done:
			t.Fatalf("heartbeat should reset watchdog, got %v", err)
		case <-time.After(15 * time.Millisecond):
		}
	}
	// 停止写入：应在下一个 idle 周期返回 errSSEIdleTimeout。
	select {
	case err := <-done:
		if !errors.Is(err, errSSEIdleTimeout) {
			t.Fatalf("watchdog err = %v, want errSSEIdleTimeout", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watchdog did not fire on idle SSE")
	}
	_ = pw.Close()
}

func TestPollerReconnectsHalfOpenSSE(t *testing.T) {
	var streamReqs int64
	var latest uint64 = 5
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&streamReqs, 1)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 200 之后永不再发任何字节的半开连接。
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/client/notifications", notificationPollHandler("tbk_ok", &latest, nil))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_ok")
	p.idleTimeout = 45 * time.Millisecond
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
		t.Fatalf("half-open SSE should be closed and reconnected, stream requests=%d", got)
	}
}

func TestPollerBaselineBeforeSSEAndExplicitZeroReplay(t *testing.T) {
	var latest uint64 = 0
	var pollReqs, streamReqs int64
	var sawBaselineBeforeStream atomic.Bool
	var headerErr atomic.Value
	mux := http.NewServeMux()
	pollHandler := notificationPollHandler("tbk_ok", &latest, &pollReqs)
	mux.HandleFunc("/api/v1/client/notifications", func(w http.ResponseWriter, r *http.Request) {
		pollHandler(w, r)
		atomic.AddInt64(&pollReqs, 1) // extra count harmless for this test
	})
	mux.HandleFunc("/api/v1/client/notifications/stream", func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt64(&pollReqs) == 0 {
			headerErr.Store("SSE stream opened before baseline poll")
		}
		if got := r.Header.Get("Last-Event-ID"); got != "0" {
			headerErr.Store(fmt.Sprintf("Last-Event-ID=%q, want explicit 0", got))
		}
		if atomic.AddInt64(&streamReqs, 1) == 1 {
			// 模拟基线返回 latest=0 之后、SSE 订阅建立之前到达的第一道提问。
			atomic.StoreUint64(&latest, 1)
		}
		sawBaselineBeforeStream.Store(atomic.LoadInt64(&pollReqs) > 0)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = fmt.Fprint(w, "id: 1\ndata: {\"latest_id\":1,\"count\":1,\"latest\":{\"id\":1,\"content\":\"first question\",\"is_private\":false,\"link\":\"/_/tester/1\"}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := testPoller(t, srv.URL, "tbk_ok")
	p.idleTimeout = 300 * time.Millisecond
	defer stopPoller(t, p)
	waitPollerState(t, p, "p-test", func(s notificationState) bool { return s.initialized && s.lastID == 1 }, time.Second)
	if errVal := headerErr.Load(); errVal != nil {
		t.Fatal(errVal)
	}
	if !sawBaselineBeforeStream.Load() {
		t.Fatal("baseline must be established before SSE opens")
	}
	if atomic.LoadInt64(&streamReqs) == 0 {
		t.Fatal("SSE was not opened")
	}
	if action := p.latestAction(); action == nil || action.QuestionID != 1 {
		t.Fatalf("first question arriving between baseline and SSE was missed: action=%+v", action)
	}
}
