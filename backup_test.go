package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type backupStubConfig struct {
	questions     int
	question429   int // 每个提问详情的前 N 次 GET 返回 429
	voteDetail429 int // 投票详情的前 N 次 GET 返回 429
	csv429        int // 每个投票 CSV 导出的前 N 次 GET 返回 429
	retryAfter    string
	omitRetry     bool
}

type backupStub struct {
	mu       sync.Mutex
	counts   map[string]int
	cfg      backupStubConfig
	requests []string
}

func newBackupStub(t *testing.T, cfg backupStubConfig) (*httptest.Server, *backupStub) {
	t.Helper()
	if cfg.questions == 0 {
		cfg.questions = 1
	}
	st := &backupStub{counts: map[string]int{}, cfg: cfg}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("备份只应发送 GET，实际 %s %s", r.Method, r.URL.Path)
		}
		st.mu.Lock()
		st.counts[r.URL.Path]++
		st.requests = append(st.requests, r.URL.Path)
		n := st.counts[r.URL.Path]
		st.mu.Unlock()

		rateLimited := func(limit int) bool {
			if limit <= 0 || n > limit {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			if !st.cfg.omitRetry {
				w.Header().Set("Retry-After", st.cfg.retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"请求过于频繁"}`))
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/client/settings":
			_, _ = w.Write([]byte(`{"user":{"id":1,"name":"箱主"},"features":{},"limits":{},"themes":[]}`))
		case r.URL.Path == "/api/v1/client/insights":
			_, _ = w.Write([]byte(`{"conclusions":[],"days":[],"hours":[]}`))
		case r.URL.Path == "/api/v1/client/questions":
			items := make([]map[string]interface{}, 0, st.cfg.questions)
			for i := 1; i <= st.cfg.questions; i++ {
				items = append(items, map[string]interface{}{"id": i, "content": fmt.Sprintf("问题 %d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": items, "has_more": false})
		case strings.HasPrefix(r.URL.Path, "/api/v1/client/questions/"):
			if rateLimited(st.cfg.question429) {
				return
			}
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/client/questions/"))
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": id, "content": fmt.Sprintf("问题 %d", id), "answer": "回答",
				"follow_ups": []interface{}{}, "ask_images": []string{}, "answer_images": []string{},
			})
		case r.URL.Path == "/api/v1/client/chats":
			_, _ = w.Write([]byte(`{"items":[],"has_more":false,"total":0}`))
		case r.URL.Path == "/api/v1/client/votes":
			_, _ = w.Write([]byte(`{"items":[{"id":7,"title":"投票","type":"single","status":"published","effective_status":"published","submission_count":1}],"has_more":false}`))
		case r.URL.Path == "/api/v1/client/votes/7":
			if rateLimited(st.cfg.voteDetail429) {
				return
			}
			_, _ = w.Write([]byte(`{"vote":{"id":7,"title":"投票","type":"single","status":"published","effective_status":"published","submission_count":1},"options":[],"form_fields":[]}`))
		case r.URL.Path == "/api/v1/client/votes/7/export":
			if rateLimited(st.cfg.csv429) {
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			_, _ = w.Write([]byte("option,count\nA,1\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func (s *backupStub) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[path]
}

func shrinkRateLimitBackoff(t *testing.T) {
	t.Helper()
	old := rateLimitRetryBaseDelay
	rateLimitRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { rateLimitRetryBaseDelay = old })
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if d, ok := parseRetryAfter("3", now); !ok || d != 3*time.Second {
		t.Fatalf("seconds = %v ok=%v", d, ok)
	}
	if d, ok := parseRetryAfter(time.Now().Add(3*time.Second).UTC().Format(http.TimeFormat), time.Now()); !ok || d < time.Second || d > 4*time.Second {
		t.Fatalf("http-date = %v ok=%v", d, ok)
	}
	if d, ok := parseRetryAfter("Wed, 21 Oct 2015 07:28:00 GMT", now); !ok || d != 0 {
		t.Fatalf("past http-date = %v ok=%v", d, ok)
	}
	for _, bad := range []string{"", "   ", "soon", "-"} {
		if _, ok := parseRetryAfter(bad, now); ok {
			t.Fatalf("parseRetryAfter(%q) should be invalid", bad)
		}
	}
}

func TestBackupRetries429OnGETAndCompletes(t *testing.T) {
	shrinkRateLimitBackoff(t)
	// Retry-After: 0 让重试立即发生，覆盖 429→重试→成功（题目详情、投票详情、CSV 三类 GET）。
	srv, stub := newBackupStub(t, backupStubConfig{questions: 2, question429: 2, voteDetail429: 1, csv429: 1, retryAfter: "0"})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	if err != nil {
		t.Fatalf("429 后重试应能完成备份: %v", err)
	}
	if b.Incomplete || len(b.Missing) != 0 {
		t.Fatalf("全部重试成功时不应标记不完整: incomplete=%v missing=%v", b.Incomplete, b.Missing)
	}
	if len(b.Questions) != 2 || len(b.Votes) != 1 || b.Votes[0].ResultsCSV == "" || b.Votes[0].ResultsError != "" {
		t.Fatalf("备份内容不完整: questions=%d votes=%+v", len(b.Questions), b.Votes)
	}
	if got := stub.count("/api/v1/client/questions/1"); got != 3 {
		t.Fatalf("提问详情应经历 2 次 429 + 1 次成功，实际请求 %d 次", got)
	}
	if got := stub.count("/api/v1/client/votes/7"); got != 2 {
		t.Fatalf("投票详情应经历 1 次 429 + 1 次成功，实际请求 %d 次", got)
	}
	if got := stub.count("/api/v1/client/votes/7/export"); got != 2 {
		t.Fatalf("CSV 导出应经历 1 次 429 + 1 次成功，实际请求 %d 次", got)
	}
}

func TestBackupRespectsRetryAfterSeconds(t *testing.T) {
	shrinkRateLimitBackoff(t)
	// 带 Retry-After: 1 的 429 必须真的等待约 1 秒后再重试（不能用很小的退避提前重试）。
	srv, stub := newBackupStub(t, backupStubConfig{questions: 1, question429: 1, retryAfter: "1"})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	started := time.Now()
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if len(b.Questions) != 1 {
		t.Fatalf("question missing after retry: %+v", b.Questions)
	}
	if elapsed < 900*time.Millisecond {
		t.Fatalf("没有遵守 Retry-After: 1（elapsed=%v）", elapsed)
	}
	if got := stub.count("/api/v1/client/questions/1"); got != 2 {
		t.Fatalf("question detail requests = %d, want 2", got)
	}
}

func TestBackup429WithoutRetryAfterUsesSafeBackoff(t *testing.T) {
	shrinkRateLimitBackoff(t)
	srv, stub := newBackupStub(t, backupStubConfig{questions: 1, question429: 1, omitRetry: true})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if len(b.Questions) != 1 || b.Incomplete {
		t.Fatalf("缺少 Retry-After 时应安全退避后完成，b=%+v", b)
	}
	if got := stub.count("/api/v1/client/questions/1"); got != 2 {
		t.Fatalf("question detail requests = %d, want 2", got)
	}
}

func TestBackupGET429ExhaustedFailsExplicitly(t *testing.T) {
	shrinkRateLimitBackoff(t)
	srv, stub := newBackupStub(t, backupStubConfig{questions: 1, question429: 100, retryAfter: "0"})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	if err == nil {
		t.Fatalf("429 重试耗尽必须明确失败，不能返回成功备份: %+v", b)
	}
	if b != nil {
		t.Fatalf("失败时不应返回半成品备份对象: %+v", b)
	}
	if !strings.Contains(err.Error(), "读取提问 #1") || !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "限流") {
		t.Fatalf("错误信息应可读并指出失败项与限流原因: %q", err.Error())
	}
	if got := stub.count("/api/v1/client/questions/1"); got != maxRateLimitRetries+1 {
		t.Fatalf("GET 重试次数应有限（最多 %d 次重试），实际请求 %d 次", maxRateLimitRetries, got)
	}
}

func TestBackupCSVFailureMarksBackupIncomplete(t *testing.T) {
	shrinkRateLimitBackoff(t)
	srv, stub := newBackupStub(t, backupStubConfig{questions: 1, csv429: 100, retryAfter: "0"})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	if err != nil {
		t.Fatalf("单个 CSV 失败应保留其余数据并显式标记不完整，而不是整体丢弃: %v", err)
	}
	if !b.Incomplete || len(b.Missing) != 1 {
		t.Fatalf("CSV 失败必须标记 incomplete 并列出缺失项: incomplete=%v missing=%v", b.Incomplete, b.Missing)
	}
	if !strings.Contains(b.Missing[0], "投票 #7") || !strings.Contains(b.Missing[0], "CSV") || !strings.Contains(b.Missing[0], "429") {
		t.Fatalf("缺失项应指出投票与原因: %q", b.Missing[0])
	}
	if len(b.Votes) != 1 || b.Votes[0].ResultsCSV != "" || !strings.Contains(b.Votes[0].ResultsError, "429") {
		t.Fatalf("投票详情应保留，CSV 缺失原因应留在 results_error: %+v", b.Votes)
	}
	if got := stub.count("/api/v1/client/votes/7/export"); got != maxRateLimitRetries+1 {
		t.Fatalf("CSV GET 重试应有限，实际请求 %d 次", got)
	}
	raw, err := marshalLocalBackup(b)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal backup: %v", err)
	}
	if decoded["incomplete"] != true {
		t.Fatalf("备份 JSON 必须持久化 incomplete 标记: %s", raw)
	}
	if _, ok := decoded["missing"]; !ok {
		t.Fatalf("备份 JSON 必须包含 missing 列表: %s", raw)
	}
}

func TestBackupCSV429ExhaustedListsMissingItem(t *testing.T) {
	shrinkRateLimitBackoff(t)
	srv, _ := newBackupStub(t, backupStubConfig{questions: 1, csv429: 100, omitRetry: true})
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	b, err := buildLocalBackup(context.Background(), api, srv.URL, &clientProfile{}, nil)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !b.Incomplete || len(b.Missing) != 1 || b.Votes[0].ResultsCSV != "" {
		t.Fatalf("CSV 持续 429 后仍应列为缺失项: %+v", b)
	}
	if !strings.Contains(b.Missing[0], "已重试") {
		t.Fatalf("缺失原因应说明重试耗尽: %q", b.Missing[0])
	}
}

func TestClientAPIPost429IsNotRetried(t *testing.T) {
	shrinkRateLimitBackoff(t)
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s %s", r.Method, r.URL.Path)
		}
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"请求过于频繁"}`))
	}))
	defer srv.Close()
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})

	// 普通 POST 动作：429 不重试、错误透传。
	if err := api.QuestionSetRead(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "请求过于频繁") {
		t.Fatalf("POST 429 error = %v", err)
	}
	// 可能创建草稿的投票 POST：429 也不能被重放（否则会重复创建草稿）。
	out, err := api.CreateVote(context.Background(), clientVotePayload{Title: voteTestStrPtr("t"), Action: "publish"})
	if err == nil || out != nil {
		t.Fatalf("CreateVote 429 应返回普通失败，out=%+v err=%v", out, err)
	}
	if got := calls; got != 2 {
		t.Fatalf("两个 POST 各应只发送 1 次（不得自动重放），实际总请求 %d 次", got)
	}
}
