package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func voteTestStrPtr(s string) *string { return &s }

func newVoteDraftStub(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *clientAPI {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	// UpdateVote 现在必须携带已读取的 revision；这些用例关注 400/403 草稿部分成功，
	// 用预设的已加载版本模拟用户已打开编辑框（避免触发额外的 GET）。
	api.rememberRevision("vote:7", "test-vote-rev")
	api.rememberRevision("vote:99", "test-vote-rev")
	return api
}

func TestCreateVotePublishValidationKeepsDraftOn400(t *testing.T) {
	var calls int
	api := newVoteDraftStub(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/client/votes" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"vote_id":42,"draft_saved":true,"error":"发布校验未通过：至少需要 2 个选项"}`))
	})

	out, err := api.CreateVote(context.Background(), clientVotePayload{
		Title: voteTestStrPtr("新建并发布"), Action: "publish", Options: []string{"只有一个选项"},
	})
	if err == nil {
		t.Fatal("400 发布校验失败应返回错误，而不是伪装成功")
	}
	if calls != 1 {
		t.Fatalf("CreateVote 不应自动重试创建（会重复建草稿），请求次数=%d", calls)
	}
	if out == nil || out.Vote.ID != 42 || out.Vote.Status != "draft" {
		t.Fatalf("应返回可识别的草稿部分成功结果，out=%+v", out)
	}
	var draftErr *voteDraftSavedError
	if !errors.As(err, &draftErr) || draftErr.VoteID != 42 {
		t.Fatalf("应返回带 vote_id 的 *voteDraftSavedError，got %#v", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || !ae.DraftSaved || ae.VoteID != 42 {
		t.Fatalf("typed error 应能解包出原始 apiError（保留状态码/draft_saved/vote_id），got %#v", ae)
	}
	if !strings.Contains(err.Error(), "至少需要 2 个选项") {
		t.Fatalf("不应吞掉服务端校验原因，got %q", err.Error())
	}
}

func TestUpdateVotePublishValidationKeepsDraftOn403WithMessage(t *testing.T) {
	api := newVoteDraftStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/client/votes/7" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"vote_id":7,"draft_saved":true,"message":"内容包含不允许发布的字段"}`))
	})
	out, err := api.UpdateVote(context.Background(), 7, clientVotePayload{Action: "publish", Title: voteTestStrPtr("更新并发布")})
	if err == nil || out == nil || out.Vote.ID != 7 || out.Vote.Status != "draft" {
		t.Fatalf("403+draft_saved 应作为部分成功返回，out=%+v err=%v", out, err)
	}
	var draftErr *voteDraftSavedError
	if !errors.As(err, &draftErr) || draftErr.VoteID != 7 {
		t.Fatalf("typed error missing: %#v", err)
	}
	if !strings.Contains(err.Error(), "不允许发布的字段") {
		t.Fatalf("message 字段应透传为原因，got %q", err.Error())
	}
}

func TestUpdateVoteDraftSavedFallsBackToKnownID(t *testing.T) {
	api := newVoteDraftStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"draft_saved":true,"error":"参数校验失败"}`))
	})
	out, err := api.UpdateVote(context.Background(), 99, clientVotePayload{Action: "publish"})
	if err == nil || out == nil || out.Vote.ID != 99 {
		t.Fatalf("更新已有草稿时 vote_id 缺失应回退到已知 ID，out=%+v err=%v", out, err)
	}
	var draftErr *voteDraftSavedError
	if !errors.As(err, &draftErr) || draftErr.VoteID != 99 {
		t.Fatalf("typed error vote id = %+v", draftErr)
	}
}

func TestPublishVoteDraftSavedIsRecognized(t *testing.T) {
	api := newVoteDraftStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"vote_id":7,"draft_saved":true,"error":"发布校验未通过"}`))
	})
	out, err := api.PublishVote(context.Background(), 7)
	if err == nil || out == nil || out.Vote.ID != 7 || out.Vote.Status != "draft" {
		t.Fatalf("PublishVote draft_saved 应可识别，out=%+v err=%v", out, err)
	}
	var draftErr *voteDraftSavedError
	if !errors.As(err, &draftErr) {
		t.Fatalf("PublishVote should return typed draft error, got %#v", err)
	}
}

func TestVoteOrdinaryFailuresAreNotSwallowed(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"plain 400", http.StatusBadRequest, `{"error":"标题不能为空"}`},
		{"draft_saved false", http.StatusBadRequest, `{"vote_id":42,"draft_saved":false,"error":"保存失败"}`},
		{"draft_saved on 500", http.StatusInternalServerError, `{"vote_id":42,"draft_saved":true,"error":"服务器内部错误"}`},
		{"draft_saved on 409", http.StatusConflict, `{"vote_id":42,"draft_saved":true,"error":"状态冲突"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newVoteDraftStub(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			out, err := api.CreateVote(context.Background(), clientVotePayload{Action: "publish"})
			if err == nil {
				t.Fatal("普通失败必须返回错误")
			}
			if out != nil {
				t.Fatalf("普通失败不应返回草稿结果，out=%+v", out)
			}
			var draftErr *voteDraftSavedError
			if errors.As(err, &draftErr) {
				t.Fatalf("普通失败不应被当作 draft_saved 部分成功: %v", err)
			}
			var ae *apiError
			if !errors.As(err, &ae) || ae.Status != tc.status {
				t.Fatalf("应保留 apiError 状态码 %d，got %#v", tc.status, err)
			}
			var payload struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal([]byte(tc.body), &payload)
			if payload.Error == "" || !strings.Contains(err.Error(), payload.Error) {
				t.Fatalf("服务端错误文案被吞：%q", err.Error())
			}
		})
	}
}
