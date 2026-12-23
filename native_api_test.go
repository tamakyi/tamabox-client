package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClientAPIProfileQuestionsAndActions(t *testing.T) {
	var (
		lastPath            string
		lastQuery           string
		lastAuth            string
		lastBody            string
		answerFormMultipart bool
		answerField         string
		answerFileName      string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastQuery = r.URL.RawQuery
		lastAuth = r.Header.Get("Authorization")
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			raw, _ := io.ReadAll(r.Body)
			lastBody = string(raw)
		} else {
			lastBody = ""
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/client/profile":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"user": map[string]interface{}{
					"id": 1, "name": "箱主", "domain": "box", "allow_chat": true, "chat_max_messages": 10,
				},
				"features": map[string]interface{}{
					"question": map[string]interface{}{"enabled": true, "open": true},
					"chat":     map[string]interface{}{"enabled": true, "open": true},
				},
				"limits": map[string]interface{}{
					"answer_content_len": 500, "followup_content_len": 200,
					"chat_message_len": 300, "chat_max_messages": 10, "max_follow_up_count": 3,
				},
				"restriction_level": "L0",
				"server_time":       "2026-12-22T12:00:00Z",
			})
		case "/api/v1/client/questions":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"items": []map[string]interface{}{
					{"id": 7, "content": "你好", "is_answered": false, "is_read": false, "is_private": false, "is_pinned": true, "created_at": "2026-12-22T11:00:00Z"},
				},
				"has_more":    true,
				"next_cursor": "7",
				"stats":       map[string]interface{}{"total": 5, "answered": 2, "unanswered": 3, "read": 1, "unread": 4, "private": 1, "pinned": 1},
			})
		case "/api/v1/client/questions/7":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": 7, "content": "你好", "answer": "在的", "is_answered": true, "is_read": true,
				"is_private": false, "is_pinned": true, "created_at": "2026-12-22T11:00:00Z",
				"ask_images":      []string{"https://cdn.example/ask.png"},
				"answer_images":   []string{"https://cdn.example/ans.png"},
				"follow_ups":      []map[string]interface{}{{"id": 3, "content": "追问", "answer": "", "created_at": "2026-12-22T11:30:00Z"}},
				"follow_up_limit": 3,
				"next_unread_id":  8,
			})
		case "/api/v1/client/questions/7/answer":
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				answerFormMultipart = true
				_ = r.ParseMultipartForm(4 << 20)
				answerField = r.FormValue("answer")
				if f, hdr, err := r.FormFile("image"); err == nil {
					answerFileName = hdr.Filename
					_, _ = io.ReadAll(f)
					_ = f.Close()
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true, "message": "回答已保存",
				"question": map[string]interface{}{
					"id": 7, "content": "你好", "answer": answerField, "is_answered": true, "is_read": true,
					"ask_images": []string{}, "answer_images": []string{"https://cdn.example/ans.png"},
					"follow_ups": []map[string]interface{}{}, "follow_up_limit": 3,
				},
			})
		case "/api/v1/client/questions/7/follow-ups/3/answer":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true, "message": "追问回答已保存",
				"question": map[string]interface{}{
					"id": 7, "content": "你好", "answer": "在的", "is_answered": true, "is_read": true,
					"ask_images": []string{}, "answer_images": []string{},
					"follow_ups":      []map[string]interface{}{{"id": 3, "content": "追问", "answer": "补充"}},
					"follow_up_limit": 3,
				},
			})
		case "/api/v1/client/questions/7/pin":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "is_pinned": false})
		case "/api/v1/client/questions/7/next-unread":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "next_unread_id": 9})
		case "/api/v1/client/questions/7/read", "/api/v1/client/questions/7/unread",
			"/api/v1/client/questions/7/private", "/api/v1/client/questions/7/public",
			"/api/v1/client/questions/7/delete":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()

	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	ctx := context.Background()

	p, err := api.Profile(ctx)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if p.User.Name != "箱主" || !p.User.AllowChat || p.Limits.AnswerContentLen != 500 || !p.Features["chat"].Open {
		t.Fatalf("profile = %+v", p)
	}
	if lastAuth != "Bearer tbk_test" {
		t.Fatalf("auth header = %q", lastAuth)
	}

	list, err := api.ListQuestions(ctx, clientQuestionListFilter{
		Status: "unanswered", Type: "private_question", Read: "unread",
		Reported: true, Sort: "oldest", Query: " 你好 ", Cursor: "10", Limit: 20,
	})
	if err != nil {
		t.Fatalf("list questions: %v", err)
	}
	if !list.HasMore || list.NextCursor != "7" || len(list.Items) != 1 || list.Items[0].ID != 7 {
		t.Fatalf("list = %+v", list)
	}
	if list.Stats == nil || list.Stats.Unread != 4 || list.Stats.Pinned != 1 {
		t.Fatalf("stats = %+v", list.Stats)
	}
	for _, want := range []string{"status=unanswered", "type=private_question", "read=unread", "reported=reported", "sort=oldest", "limit=20", "cursor=10"} {
		if !strings.Contains(lastQuery, want) {
			t.Errorf("query %q missing %q", lastQuery, want)
		}
	}
	if !strings.Contains(lastQuery, "q=%E4%BD%A0%E5%A5%BD") {
		t.Errorf("query should trim and encode keyword: %q", lastQuery)
	}

	detail, err := api.GetQuestion(ctx, 7)
	if err != nil {
		t.Fatalf("get question: %v", err)
	}
	if detail.ID != 7 || len(detail.AskImages) != 1 || len(detail.FollowUps) != 1 || detail.NextUnreadID != 8 || detail.FollowUpLimit != 3 {
		t.Fatalf("detail = %+v", detail)
	}

	// 带图片回答走 multipart。
	imgPath := filepath.Join(t.TempDir(), "answer.png")
	if err := os.WriteFile(imgPath, []byte("fake-image-bytes"), 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	msg, answered, err := api.AnswerQuestion(ctx, 7, "带图回答", imgPath)
	if err != nil {
		t.Fatalf("answer question: %v", err)
	}
	if !answerFormMultipart || answerField != "带图回答" || answerFileName != "answer.png" {
		t.Fatalf("multipart answer: multipart=%v field=%q file=%q", answerFormMultipart, answerField, answerFileName)
	}
	if msg != "回答已保存" || answered == nil || answered.Answer != "带图回答" || !answered.IsAnswered {
		t.Fatalf("answer = %q %+v", msg, answered)
	}

	// 追问回答走 JSON。
	msg, followed, err := api.AnswerFollowUp(ctx, 7, 3, "补充")
	if err != nil {
		t.Fatalf("answer follow-up: %v", err)
	}
	if msg != "追问回答已保存" || followed == nil || len(followed.FollowUps) != 1 || followed.FollowUps[0].Answer != "补充" {
		t.Fatalf("follow-up = %q %+v", msg, followed)
	}
	if !strings.Contains(lastBody, `"answer":"补充"`) {
		t.Fatalf("follow-up body = %q", lastBody)
	}

	pinned, err := api.QuestionTogglePin(ctx, 7)
	if err != nil || pinned {
		t.Fatalf("toggle pin: pinned=%v err=%v", pinned, err)
	}
	next, err := api.QuestionNextUnread(ctx, 7)
	if err != nil || next != 9 {
		t.Fatalf("next unread: next=%d err=%v", next, err)
	}
	if err := api.QuestionSetRead(ctx, 7); err != nil {
		t.Fatalf("set read: %v", err)
	}
	if err := api.QuestionSetUnread(ctx, 7); err != nil {
		t.Fatalf("set unread: %v", err)
	}
	if err := api.QuestionSetPrivate(ctx, 7); err != nil {
		t.Fatalf("set private: %v", err)
	}
	if err := api.QuestionSetPublic(ctx, 7); err != nil {
		t.Fatalf("set public: %v", err)
	}
	if err := api.QuestionDelete(ctx, 7); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if lastPath != "/api/v1/client/questions/7/delete" || lastAuth != "Bearer tbk_test" {
		t.Fatalf("last request path=%q auth=%q", lastPath, lastAuth)
	}
}

func TestClientAPIChatsFlow(t *testing.T) {
	var sawMultipart bool
	var sendContent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/client/chats":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"items": []map[string]interface{}{
					{"token": "tok_1", "first_message": "在吗", "message_count": 2, "max_messages": 10, "created_at": "2026-12-22T10:00:00Z"},
				},
				"total": 1, "has_more": false,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/client/chats/tok_1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true, "token": "tok_1", "message_count": 2, "max_messages": 10,
				"is_closed": false, "is_blocked": false, "chat_enabled": true, "can_send": true,
				"chat_message_limit": 300, "created_at": "2026-12-22T10:00:00Z",
				"messages": []map[string]interface{}{
					{"id": 1, "sender_id": 2, "mine": false, "content": "在吗", "created_at": "2026-12-22T10:00:00Z"},
					{"id": 2, "sender_id": 1, "mine": true, "content": "在的", "created_at": "2026-12-22T10:01:00Z"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/client/chats/tok_1/messages":
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				sawMultipart = true
				_ = r.ParseMultipartForm(4 << 20)
				sendContent = r.FormValue("content")
				if f, _, err := r.FormFile("image"); err == nil {
					_, _ = io.ReadAll(f)
					_ = f.Close()
				}
			} else {
				raw, _ := io.ReadAll(r.Body)
				var payload struct {
					Content string `json:"content"`
				}
				_ = json.Unmarshal(raw, &payload)
				sendContent = payload.Content
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":           true,
				"message":      map[string]interface{}{"id": 3, "sender_id": 1, "mine": true, "content": sendContent, "created_at": "2026-12-22T10:02:00Z"},
				"conversation": map[string]interface{}{"token": "tok_1", "message_count": 3, "max_messages": 10, "is_closed": false, "can_send": true},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/client/chats/tok_1/block":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "is_blocked": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/client/chats/tok_1/delete":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"聊天不存在"}`))
		}
	}))
	defer srv.Close()

	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_chat"})
	ctx := context.Background()

	list, err := api.ListChats(ctx, "", 0)
	if err != nil || len(list.Items) != 1 || list.Items[0].Token != "tok_1" || list.Items[0].MessageCount != 2 {
		t.Fatalf("list chats = %+v err=%v", list, err)
	}
	detail, err := api.GetChat(ctx, "tok_1")
	if err != nil || len(detail.Messages) != 2 || !detail.CanSend || !detail.ChatEnabled {
		t.Fatalf("get chat = %+v err=%v", detail, err)
	}

	msg, conv, err := api.SendChatMessage(ctx, "tok_1", "纯文本", "")
	if err != nil || msg.ID != 3 || msg.Content != "纯文本" || conv == nil || conv.MessageCount != 3 || sawMultipart {
		t.Fatalf("send text = %+v %+v err=%v", msg, conv, err)
	}
	imgPath := filepath.Join(t.TempDir(), "chat.png")
	if err := os.WriteFile(imgPath, []byte("img"), 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	msg, conv, err = api.SendChatMessage(ctx, "tok_1", "带图", imgPath)
	if err != nil || !sawMultipart || sendContent != "带图" || msg == nil || conv == nil {
		t.Fatalf("send image = %+v %+v multipart=%v content=%q err=%v", msg, conv, sawMultipart, sendContent, err)
	}
	blocked, err := api.ToggleChatBlock(ctx, "tok_1")
	if err != nil || !blocked {
		t.Fatalf("block = %v err=%v", blocked, err)
	}
	if err := api.DeleteChat(ctx, "tok_1"); err != nil {
		t.Fatalf("delete chat: %v", err)
	}
}

func TestClientAPIErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/client/questions":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"客户端密钥无效"}`))
		case "/api/v1/client/questions/1/unread":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"已回答的提问不能标记为未读"}`))
		default:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"请求过于频繁"}`))
		}
	}))
	defer srv.Close()

	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_bad"})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := api.ListQuestions(ctx, clientQuestionListFilter{}); !errors.Is(err, errClientKeyInvalid) {
		t.Fatalf("401 should map to errClientKeyInvalid, got %v", err)
	}
	err := api.QuestionSetUnread(ctx, 1)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Message != "已回答的提问不能标记为未读" {
		t.Fatalf("409 error = %#v", err)
	}
	if err := api.QuestionSetRead(ctx, 2); err == nil || !strings.Contains(err.Error(), "请求过于频繁") {
		t.Fatalf("429 error = %v", err)
	}
}

func TestClientAPISettingsAndVotes(t *testing.T) {
	var lastPath, lastAuth, lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		lastBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/client/settings":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"user":     map[string]interface{}{"id": 1, "name": "箱主", "domain": "box", "language": "zh-CN"},
				"security": map[string]interface{}{"has_page_password": true, "totp_enabled": false},
				"features": map[string]interface{}{
					"question": map[string]interface{}{"key": "question", "enabled": true, "open": true, "mode": "always"},
				},
				"limits": map[string]interface{}{"answer_content_len": 500},
				"themes": []map[string]interface{}{{"slug": "sakura", "name": "樱花"}},
			})
		case "/api/v1/client/settings/features/update":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		case "/api/v1/client/votes":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"items":    []map[string]interface{}{{"id": 7, "title": "投票", "status": "draft", "type": "single", "option_count": 2}},
				"has_more": false,
			})
		case "/api/v1/client/votes/7":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"vote":        map[string]interface{}{"id": 7, "title": "投票", "status": "draft", "type": "single"},
				"options":     []map[string]interface{}{{"id": 1, "content": "A"}, {"id": 2, "content": "B"}},
				"form_fields": []map[string]interface{}{}, "can_edit": true, "can_publish": true,
			})
		case "/api/v1/client/votes/7/publish":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"vote":    map[string]interface{}{"id": 7, "title": "投票", "status": "published", "effective_status": "published"},
				"options": []map[string]interface{}{}, "form_fields": []map[string]interface{}{},
			})
		case "/api/v1/client/client-keys":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"items":  []map[string]interface{}{{"id": 3, "device_name": "PC"}},
				"policy": map[string]interface{}{"lifetime_days": 365, "max_active": 10},
			})
		case "/api/v1/client/settings/totp/setup":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "secret": "SECRET", "provisioning_uri": "otpauth://x"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()

	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	ctx := context.Background()

	settings, err := api.GetSettings(ctx)
	if err != nil || settings.User.Name != "箱主" || !settings.Security.HasPagePassword || settings.Features["question"].Mode != "always" || len(settings.Themes) != 1 {
		t.Fatalf("settings = %+v err=%v", settings, err)
	}
	if err := api.UpdateFeature(ctx, map[string]interface{}{"feature": "question", "enabled": true}); err != nil {
		t.Fatalf("update feature: %v", err)
	}
	if lastPath != "/api/v1/client/settings/features/update" || lastAuth != "Bearer tbk_test" || !strings.Contains(lastBody, `"feature":"question"`) {
		t.Fatalf("update feature request path=%q auth=%q body=%q", lastPath, lastAuth, lastBody)
	}

	votes, err := api.ListVotes(ctx, "draft", "", 20)
	if err != nil || len(votes.Items) != 1 || votes.Items[0].ID != 7 {
		t.Fatalf("list votes = %+v err=%v", votes, err)
	}
	detail, err := api.GetVote(ctx, 7)
	if err != nil || len(detail.Options) != 2 || !detail.CanPublish {
		t.Fatalf("vote detail = %+v err=%v", detail, err)
	}
	published, err := api.PublishVote(ctx, 7)
	if err != nil || published.Vote.Status != "published" {
		t.Fatalf("publish vote = %+v err=%v", published, err)
	}
	keys, err := api.ListClientKeys(ctx)
	if err != nil || len(keys.Items) != 1 || keys.Policy.MaxActive != 10 {
		t.Fatalf("keys = %+v err=%v", keys, err)
	}
	secret, uri, err := api.TOTPSetup(ctx, "pwd", "")
	if err != nil || secret != "SECRET" || uri != "otpauth://x" {
		t.Fatalf("totp setup = %q %q err=%v", secret, uri, err)
	}
}
