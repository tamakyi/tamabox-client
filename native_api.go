package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 原生客户端 JSON API 客户端（/api/v1/client/**）。
// 全部用设备密钥（Authorization: Bearer）鉴权，不依赖 WebView / session / CSRF。

type apiError struct {
	Status  int
	Message string
	// 并发编辑冲突：服务端返回 HTTP 409 + conflict:true；Revision 是当前最新摘要。
	// Code 为 "edit_conflict"（版本不匹配）或 "revision_required"（旧客户端/未先读取）。
	Conflict bool
	Code     string
	Revision string
	// VoteID/DraftSaved 来自投票“创建并发布/更新并发布”校验失败（400/403）的响应体：
	// 服务端可能已经落库草稿并返回 {vote_id, draft_saved:true, error/message}。
	VoteID     uint
	DraftSaved bool
}

func (e *apiError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	if e != nil {
		return fmt.Sprintf("站点返回 HTTP %d", e.Status)
	}
	return "请求失败"
}

// voteDraftSavedError 表示“创建/更新并发布”被服务端以 400/403 拒绝，但响应明确声明
// 草稿已保存（draft_saved:true，可能带 vote_id）。这是可识别的部分成功：调用方应转为
// 草稿态并刷新列表，提示“草稿已保存，但发布校验未通过”，而不是当作普通失败让用户重试。
// Unwrap 到 *apiError，普通错误分类（状态码/服务端文案）仍然可用。
type voteDraftSavedError struct {
	VoteID uint
	Cause  *apiError
}

func (e *voteDraftSavedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		if msg := strings.TrimSpace(e.Cause.Message); msg != "" {
			return msg
		}
	}
	return "草稿已保存，但发布校验未通过"
}

func (e *voteDraftSavedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// voteDetailFromDraftError 把 400/403 且 draft_saved:true 的响应转成可识别的部分成功结果：
// 返回带有 vote_id/草稿状态的 Vote 对象和 *voteDraftSavedError；其余错误原样返回（不吞普通失败）。
func voteDetailFromDraftError(err error, fallbackID uint) (*clientVoteDetail, error) {
	var ae *apiError
	if !errors.As(err, &ae) || ae == nil {
		return nil, err
	}
	if !ae.DraftSaved || (ae.Status != http.StatusBadRequest && ae.Status != http.StatusForbidden) {
		return nil, err
	}
	id := ae.VoteID
	if id == 0 {
		id = fallbackID
	}
	out := &clientVoteDetail{Vote: clientVoteSummary{ID: id, Status: "draft", EffectiveStatus: "draft"}}
	normalizeVoteDetail(out)
	return out, &voteDraftSavedError{VoteID: id, Cause: ae}
}

type clientAPI struct {
	server string
	token  string
	hc     *http.Client

	editMu    sync.Mutex
	revisions map[string]string
}

const (
	// maxRateLimitRetries GET 遇到 429 时的最大重试次数（不重试 POST 等可能产生副作用的请求）。
	maxRateLimitRetries = 4
	// maxRateLimitWait 单次 Retry-After 等待上限；超过则明确报错而不是盲目等待/提前重试。
	maxRateLimitWait = 60 * time.Second
)

// rateLimitRetryBaseDelay 无 Retry-After 时的安全指数退避基数；单测可缩短。
var rateLimitRetryBaseDelay = 500 * time.Millisecond

// rateLimitRetryError 表示 429 后按 Retry-After 等待不可行（超上限）或等待过程中被取消。
type rateLimitRetryError struct{ msg string }

func (e *rateLimitRetryError) Error() string { return e.msg }

// parseRetryAfter 解析 Retry-After（整数秒或 HTTP-date）；格式无效/缺失返回 ok=false 由调用方安全退避。
func parseRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs < 0 {
			secs = 0
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(raw); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func rateLimitBackoff(attempt int) time.Duration {
	d := rateLimitRetryBaseDelay
	for i := 0; i < attempt; i++ {
		d *= 2
		if d > 8*time.Second {
			d = 8 * time.Second
			break
		}
	}
	if d <= 0 {
		d = 500 * time.Millisecond
	}
	return d
}

// waitRateLimitRetry 在 429 后等待：优先遵守 Retry-After，缺失/无效时安全指数退避；
// 等待超过上限或 ctx 取消时返回明确错误（绝不提前重试）。
func waitRateLimitRetry(ctx context.Context, retryAfterHeader string, attempt int) error {
	delay, ok := parseRetryAfter(retryAfterHeader, time.Now())
	if !ok {
		delay = rateLimitBackoff(attempt)
	}
	if delay > maxRateLimitWait {
		return &rateLimitRetryError{msg: fmt.Sprintf("站点限流（HTTP 429），要求等待 %s，超过自动重试上限 %s", delay.Round(time.Second), maxRateLimitWait)}
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// doGETWithRateLimitRetry 只对幂等的 GET 请求做有限次 429 重试；POST 等请求绝不能走这里。
// 返回最终响应（最后一次 429 时由调用方生成明确的限流错误）。
func (c *clientAPI) doGETWithRateLimitRetry(ctx context.Context, req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests || attempt >= maxRateLimitRetries {
			return resp, nil
		}
		waitErr := waitRateLimitRetry(ctx, resp.Header.Get("Retry-After"), attempt)
		if waitErr != nil {
			_ = resp.Body.Close()
			return nil, waitErr
		}
		_ = resp.Body.Close()
	}
}

func rateLimitExhaustedMessage(prefix string) string {
	return fmt.Sprintf("%s站点限流（HTTP 429），已重试 %d 次仍失败", prefix, maxRateLimitRetries)
}

func newClientAPI(key *keyFile) *clientAPI {
	return &clientAPI{
		server: strings.TrimRight(strings.TrimSpace(key.Server), "/"),
		token:  strings.TrimSpace(key.Token),
		hc:     &http.Client{Timeout: 20 * time.Second, Transport: clientTransport},
	}
}

func (c *clientAPI) rememberRevision(key, rev string) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return
	}
	c.editMu.Lock()
	if c.revisions == nil {
		c.revisions = map[string]string{}
	}
	c.revisions[key] = rev
	c.editMu.Unlock()
}

func (c *clientAPI) cachedRevision(key string) string {
	c.editMu.Lock()
	defer c.editMu.Unlock()
	return c.revisions[key]
}

func (c *clientAPI) rememberQuestionRevisions(d *clientQuestionDetail) {
	if d == nil {
		return
	}
	c.rememberRevision(fmt.Sprintf("answer:%d", d.ID), d.AnswerRevision)
	for i := range d.FollowUps {
		fu := &d.FollowUps[i]
		c.rememberRevision(fmt.Sprintf("followup:%d:%d", d.ID, fu.ID), fu.Revision)
	}
}

func editForce(force []bool) bool { return len(force) > 0 && force[0] }

// isEditConflict 判断错误是否为服务端并发编辑 409。
func isEditConflict(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae != nil && ae.Conflict && ae.Status == http.StatusConflict
}

type editRequest struct {
	revision string
	force    bool
	cacheKey string
}

func (c *clientAPI) request(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, out interface{}) error {
	return c.requestWithEdit(ctx, method, path, query, body, contentType, out, editRequest{})
}

func (c *clientAPI) requestWithEdit(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, out interface{}, edit editRequest) error {
	u := c.server + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return errors.New("请求地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	setClientHeaders(req)
	if edit.revision != "" {
		req.Header.Set("X-Edit-Revision", edit.revision)
	}
	if edit.force {
		req.Header.Set("X-Edit-Force", "1")
	}

	var resp *http.Response
	if method == http.MethodGet {
		resp, err = c.doGETWithRateLimitRetry(ctx, req)
	} else {
		// 非 GET（尤其是 POST）绝不自动重放，避免重复创建/修改服务端数据。
		resp, err = c.hc.Do(req)
	}
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("请求超时，请稍后重试")
		}
		var rl *rateLimitRetryError
		if errors.As(err, &rl) {
			return rl
		}
		return errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))

	if resp.StatusCode == http.StatusUnauthorized {
		return errClientKeyInvalid
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var payload struct {
			Error      string `json:"error"`
			Message    string `json:"message"`
			VoteID     uint   `json:"vote_id"`
			DraftSaved bool   `json:"draft_saved"`
			Conflict   bool   `json:"conflict"`
			Code       string `json:"code"`
			Revision   string `json:"revision"`
		}
		parsed := json.Unmarshal(raw, &payload) == nil
		if resp.StatusCode == http.StatusTooManyRequests && method == http.MethodGet {
			msg := rateLimitExhaustedMessage("")
			if parsed {
				if s := strings.TrimSpace(payload.Error); s != "" {
					msg += "：" + s
				} else if s := strings.TrimSpace(payload.Message); s != "" {
					msg += "：" + s
				}
			}
			return &apiError{Status: resp.StatusCode, Message: msg}
		}
		if parsed {
			if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
				ae := &apiError{Status: resp.StatusCode, VoteID: payload.VoteID, DraftSaved: payload.DraftSaved, Conflict: payload.Conflict, Code: payload.Code, Revision: payload.Revision}
				switch {
				case strings.TrimSpace(payload.Error) != "":
					ae.Message = payload.Error
					return ae
				case strings.TrimSpace(payload.Message) != "":
					ae.Message = payload.Message
					return ae
				case payload.DraftSaved || payload.VoteID != 0:
					ae.Message = fmt.Sprintf("站点返回 HTTP %d", resp.StatusCode)
					return ae
				}
			}
			if strings.TrimSpace(payload.Error) != "" {
				return &apiError{Status: resp.StatusCode, Message: payload.Error, Conflict: payload.Conflict, Code: payload.Code, Revision: payload.Revision}
			}
			// 公开 AJAX 接口（例如 /api/v1/explore）沿用 code/message 错误体，
			// 原生 /api/v1/client/** 使用 error；两者都透传服务端给用户看的文案。
			if strings.TrimSpace(payload.Message) != "" {
				return &apiError{Status: resp.StatusCode, Message: payload.Message, Conflict: payload.Conflict, Code: payload.Code, Revision: payload.Revision}
			}
		}
		return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("站点返回 HTTP %d", resp.StatusCode)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("站点返回的数据格式无效")
		}
	}
	if edit.cacheKey != "" {
		var envelope struct {
			Revision string `json:"revision"`
		}
		if json.Unmarshal(raw, &envelope) == nil && envelope.Revision != "" {
			c.rememberRevision(edit.cacheKey, envelope.Revision)
		}
	}
	return nil
}

func (c *clientAPI) doJSON(ctx context.Context, method, path string, query url.Values, payload interface{}, out interface{}, edits ...editRequest) error {
	var edit editRequest
	if len(edits) > 0 {
		edit = edits[0]
	}
	var body io.Reader
	contentType := ""
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return errors.New("请求数据编码失败")
		}
		body = bytes.NewReader(raw)
		contentType = "application/json"
	}
	return c.requestWithEdit(ctx, method, path, query, body, contentType, out, edit)
}

func (c *clientAPI) doAction(ctx context.Context, path string, out interface{}) error {
	return c.request(ctx, http.MethodPost, path, nil, nil, "", out)
}

func (c *clientAPI) doMultipart(ctx context.Context, method, path string, fields map[string]string, fileField, filePath string, out interface{}, edits ...editRequest) error {
	var edit editRequest
	if len(edits) > 0 {
		edit = edits[0]
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return errors.New("请求数据编码失败")
		}
	}
	if fileField != "" && filePath != "" {
		uploadPath, uploadName, cleanup := prepareUploadImage(filePath)
		defer cleanup()
		f, err := os.Open(uploadPath)
		if err != nil {
			return errors.New("无法读取选择的图片：" + err.Error())
		}
		part, err := mw.CreateFormFile(fileField, uploadName)
		if err != nil {
			_ = f.Close()
			return errors.New("请求数据编码失败")
		}
		_, copyErr := io.Copy(part, io.LimitReader(f, 16<<20))
		_ = f.Close()
		if copyErr != nil {
			return errors.New("读取图片失败")
		}
	}
	if err := mw.Close(); err != nil {
		return errors.New("请求数据编码失败")
	}
	return c.requestWithEdit(ctx, method, path, nil, &buf, mw.FormDataContentType(), out, edit)
}

// ---- profile ----

type clientProfileUser struct {
	ID              uint   `json:"id"`
	Name            string `json:"name"`
	Domain          string `json:"domain"`
	Avatar          string `json:"avatar"`
	Language        string `json:"language"`
	AllowChat       bool   `json:"allow_chat"`
	ChatMaxMessages int    `json:"chat_max_messages"`
}

type clientFeatureState struct {
	Enabled    bool   `json:"enabled"`
	Open       bool   `json:"open"`
	Reason     string `json:"reason"`
	QuotaLimit int64  `json:"quota_limit"`
	QuotaCount int64  `json:"quota_count"`
}

type clientProfileLimits struct {
	AnswerContentLen   int `json:"answer_content_len"`
	FollowUpContentLen int `json:"followup_content_len"`
	ChatMessageLen     int `json:"chat_message_len"`
	ChatMaxMessages    int `json:"chat_max_messages"`
	MaxFollowUpCount   int `json:"max_follow_up_count"`
}

type clientProfile struct {
	User             clientProfileUser             `json:"user"`
	Features         map[string]clientFeatureState `json:"features"`
	Limits           clientProfileLimits           `json:"limits"`
	RestrictionLevel string                        `json:"restriction_level"`
	ServerTime       time.Time                     `json:"server_time"`
}

func (c *clientAPI) Profile(ctx context.Context) (*clientProfile, error) {
	var out clientProfile
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/profile", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- questions ----

type clientQuestionListItem struct {
	ID          uint      `json:"id"`
	Content     string    `json:"content"`
	IsAnswered  bool      `json:"is_answered"`
	IsRead      bool      `json:"is_read"`
	IsPrivate   bool      `json:"is_private"`
	IsPinned    bool      `json:"is_pinned"`
	ReportCount int64     `json:"report_count"`
	CreatedAt   time.Time `json:"created_at"`
}

type clientQuestionStats struct {
	Total      int64 `json:"total"`
	Answered   int64 `json:"answered"`
	Unanswered int64 `json:"unanswered"`
	Read       int64 `json:"read"`
	Unread     int64 `json:"unread"`
	Private    int64 `json:"private"`
	Pinned     int64 `json:"pinned"`
}

type clientQuestionListResponse struct {
	Items      []clientQuestionListItem `json:"items"`
	HasMore    bool                     `json:"has_more"`
	NextCursor string                   `json:"next_cursor"`
	Stats      *clientQuestionStats     `json:"stats"`
}

type clientFollowUpItem struct {
	ID        uint      `json:"id"`
	Content   string    `json:"content"`
	Answer    string    `json:"answer"`
	Revision  string    `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
}

type clientQuestionDetail struct {
	ID             uint                 `json:"id"`
	Content        string               `json:"content"`
	Answer         string               `json:"answer"`
	AnswerRevision string               `json:"answer_revision"`
	IsAnswered     bool                 `json:"is_answered"`
	IsRead         bool                 `json:"is_read"`
	IsPrivate      bool                 `json:"is_private"`
	IsPinned       bool                 `json:"is_pinned"`
	ReportCount    int64                `json:"report_count"`
	CreatedAt      time.Time            `json:"created_at"`
	AnsweredAt     *time.Time           `json:"answered_at"`
	AskImages      []string             `json:"ask_images"`
	AnswerImages   []string             `json:"answer_images"`
	FollowUps      []clientFollowUpItem `json:"follow_ups"`
	FollowUpLimit  int                  `json:"follow_up_limit"`
	NextUnreadID   uint                 `json:"next_unread_id"`
}

type clientQuestionDetailResponse struct {
	OK       bool                 `json:"ok"`
	Message  string               `json:"message"`
	Question clientQuestionDetail `json:"question"`
}

type clientQuestionListFilter struct {
	Status   string
	Type     string
	Read     string
	Reported bool
	Sort     string
	Query    string
	Cursor   string
	Limit    int
}

func (c *clientAPI) ListQuestions(ctx context.Context, f clientQuestionListFilter) (*clientQuestionListResponse, error) {
	q := url.Values{}
	if f.Status != "" {
		q.Set("status", f.Status)
	}
	if f.Type != "" {
		q.Set("type", f.Type)
	}
	if f.Read != "" {
		q.Set("read", f.Read)
	}
	if f.Reported {
		q.Set("reported", "reported")
	}
	if f.Sort != "" {
		q.Set("sort", f.Sort)
	}
	if s := strings.TrimSpace(f.Query); s != "" {
		q.Set("q", s)
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	var out clientQuestionListResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/questions", q, nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []clientQuestionListItem{}
	}
	return &out, nil
}

func (c *clientAPI) GetQuestion(ctx context.Context, id uint) (*clientQuestionDetail, error) {
	var out clientQuestionDetail
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/client/questions/%d", id), nil, nil, &out); err != nil {
		return nil, err
	}
	normalizeQuestionDetail(&out)
	c.rememberQuestionRevisions(&out)
	return &out, nil
}

func normalizeQuestionDetail(d *clientQuestionDetail) {
	if d == nil {
		return
	}
	if d.AskImages == nil {
		d.AskImages = []string{}
	}
	if d.AnswerImages == nil {
		d.AnswerImages = []string{}
	}
	if d.FollowUps == nil {
		d.FollowUps = []clientFollowUpItem{}
	}
}

func (c *clientAPI) ensureRevision(ctx context.Context, key string, fetch func(context.Context) error) (string, error) {
	if rev := c.cachedRevision(key); rev != "" {
		return rev, nil
	}
	if fetch != nil {
		if err := fetch(ctx); err != nil {
			return "", err
		}
	}
	return c.cachedRevision(key), nil
}

func (c *clientAPI) AnswerQuestion(ctx context.Context, id uint, answer, imagePath string, force ...bool) (string, *clientQuestionDetail, error) {
	path := fmt.Sprintf("/api/v1/client/questions/%d/answer", id)
	var out clientQuestionDetailResponse
	rev, err := c.ensureRevision(ctx, fmt.Sprintf("answer:%d", id), func(ctx context.Context) error {
		_, err := c.GetQuestion(ctx, id)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	edit := editRequest{revision: rev, force: editForce(force)}
	if imagePath != "" {
		err = c.doMultipart(ctx, http.MethodPost, path, map[string]string{"answer": answer}, "image", imagePath, &out, edit)
	} else {
		err = c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"answer": answer}, &out, edit)
	}
	if err != nil {
		return "", nil, err
	}
	normalizeQuestionDetail(&out.Question)
	c.rememberQuestionRevisions(&out.Question)
	return out.Message, &out.Question, nil
}

func (c *clientAPI) AnswerFollowUp(ctx context.Context, questionID, followUpID uint, answer string, force ...bool) (string, *clientQuestionDetail, error) {
	path := fmt.Sprintf("/api/v1/client/questions/%d/follow-ups/%d/answer", questionID, followUpID)
	var out clientQuestionDetailResponse
	rev, err := c.ensureRevision(ctx, fmt.Sprintf("followup:%d:%d", questionID, followUpID), func(ctx context.Context) error {
		_, err := c.GetQuestion(ctx, questionID)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	if err := c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"answer": answer}, &out, editRequest{revision: rev, force: editForce(force)}); err != nil {
		return "", nil, err
	}
	normalizeQuestionDetail(&out.Question)
	c.rememberQuestionRevisions(&out.Question)
	return out.Message, &out.Question, nil
}

type clientActionBoolResponse struct {
	OK        bool  `json:"ok"`
	IsRead    *bool `json:"is_read"`
	IsPinned  *bool `json:"is_pinned"`
	IsPrivate *bool `json:"is_private"`
}

func (c *clientAPI) QuestionSetRead(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/read", id), nil)
}

func (c *clientAPI) QuestionSetUnread(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/unread", id), nil)
}

func (c *clientAPI) QuestionTogglePin(ctx context.Context, id uint) (bool, error) {
	var out clientActionBoolResponse
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/pin", id), &out); err != nil {
		return false, err
	}
	if out.IsPinned == nil {
		return false, nil
	}
	return *out.IsPinned, nil
}

func (c *clientAPI) QuestionNextUnread(ctx context.Context, id uint) (uint, error) {
	var out struct {
		OK           bool `json:"ok"`
		NextUnreadID uint `json:"next_unread_id"`
	}
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/next-unread", id), &out); err != nil {
		return 0, err
	}
	return out.NextUnreadID, nil
}

func (c *clientAPI) QuestionSetPrivate(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/private", id), nil)
}

func (c *clientAPI) QuestionSetPublic(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/public", id), nil)
}

func (c *clientAPI) QuestionDelete(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/questions/%d/delete", id), nil)
}

// ---- chats ----

type clientConversationListItem struct {
	Token        string    `json:"token"`
	FirstMessage string    `json:"first_message"`
	IsBlocked    bool      `json:"is_blocked"`
	IsClosed     bool      `json:"is_closed"`
	MessageCount int       `json:"message_count"`
	MaxMessages  int       `json:"max_messages"`
	CreatedAt    time.Time `json:"created_at"`
}

type clientConversationListResponse struct {
	Items      []clientConversationListItem `json:"items"`
	Total      int64                        `json:"total"`
	HasMore    bool                         `json:"has_more"`
	NextCursor string                       `json:"next_cursor"`
}

type clientChatMessage struct {
	ID        uint      `json:"id"`
	SenderID  uint      `json:"sender_id"`
	Mine      bool      `json:"mine"`
	Content   string    `json:"content"`
	Images    []string  `json:"images"`
	Blocked   bool      `json:"blocked"`
	CreatedAt time.Time `json:"created_at"`
}

type clientConversationDetail struct {
	OK               bool                `json:"ok"`
	Token            string              `json:"token"`
	MessageCount     int                 `json:"message_count"`
	MaxMessages      int                 `json:"max_messages"`
	IsClosed         bool                `json:"is_closed"`
	IsBlocked        bool                `json:"is_blocked"`
	ChatEnabled      bool                `json:"chat_enabled"`
	CanSend          bool                `json:"can_send"`
	ChatMessageLimit int                 `json:"chat_message_limit"`
	CreatedAt        time.Time           `json:"created_at"`
	Messages         []clientChatMessage `json:"messages"`
}

type clientConversationRef struct {
	Token        string `json:"token"`
	MessageCount int    `json:"message_count"`
	MaxMessages  int    `json:"max_messages"`
	IsClosed     bool   `json:"is_closed"`
	CanSend      bool   `json:"can_send"`
}

type clientConversationSendResponse struct {
	OK           bool                  `json:"ok"`
	Message      clientChatMessage     `json:"message"`
	Conversation clientConversationRef `json:"conversation"`
}

func (c *clientAPI) ListChats(ctx context.Context, cursor string, limit int) (*clientConversationListResponse, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out clientConversationListResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/chats", q, nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []clientConversationListItem{}
	}
	return &out, nil
}

func (c *clientAPI) GetChat(ctx context.Context, token string) (*clientConversationDetail, error) {
	var out clientConversationDetail
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/chats/"+url.PathEscape(token), nil, nil, &out); err != nil {
		return nil, err
	}
	if out.Messages == nil {
		out.Messages = []clientChatMessage{}
	}
	return &out, nil
}

func (c *clientAPI) SendChatMessage(ctx context.Context, token, content, imagePath string) (*clientChatMessage, *clientConversationRef, error) {
	path := "/api/v1/client/chats/" + url.PathEscape(token) + "/messages"
	var out clientConversationSendResponse
	var err error
	if imagePath != "" {
		err = c.doMultipart(ctx, http.MethodPost, path, map[string]string{"content": content}, "image", imagePath, &out)
	} else {
		err = c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"content": content}, &out)
	}
	if err != nil {
		return nil, nil, err
	}
	return &out.Message, &out.Conversation, nil
}

func (c *clientAPI) ToggleChatBlock(ctx context.Context, token string) (bool, error) {
	var out struct {
		OK        bool `json:"ok"`
		IsBlocked bool `json:"is_blocked"`
	}
	if err := c.doAction(ctx, "/api/v1/client/chats/"+url.PathEscape(token)+"/block", &out); err != nil {
		return false, err
	}
	return out.IsBlocked, nil
}

func (c *clientAPI) DeleteChat(ctx context.Context, token string) error {
	return c.doAction(ctx, "/api/v1/client/chats/"+url.PathEscape(token)+"/delete", nil)
}

// defaultScanDevice 扫码登录时未填写设备名则使用主机名，便于箱主在已授权设备里辨认。
func defaultScanDevice() string {
	host, err := os.Hostname()
	if err != nil {
		return "狼的提问箱客户端"
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "狼的提问箱客户端"
	}
	if rs := []rune(host); len(rs) > 50 {
		host = string(rs[:50])
	}
	return host
}

// ---- settings ----

type clientSettingsUser struct {
	ID                uint   `json:"id"`
	Name              string `json:"name"`
	Email             string `json:"email"`
	Domain            string `json:"domain"`
	Avatar            string `json:"avatar"`
	Language          string `json:"language"`
	NotifyEmail       bool   `json:"notify_email"`
	TelegramChatID    string `json:"telegram_chat_id"`
	AllowChat         bool   `json:"allow_chat"`
	ChatMaxMessages   int    `json:"chat_max_messages"`
	DailyMessageLimit int    `json:"daily_message_limit"`
	ShowInHome        bool   `json:"show_in_home"`
	Tags              string `json:"tags"`
}

type clientSettingsProfile struct {
	Intro                string `json:"intro"`
	IntroColor           string `json:"intro_color"`
	UsernameColor        string `json:"username_color"`
	Background           string `json:"background"`
	BackgroundImage      string `json:"background_image"`
	BackgroundImageAlpha string `json:"background_image_alpha"`
	QrCodeBackColor      string `json:"qrcode_backcolor"`
	QrCodeColor          string `json:"qrcode_color"`
	QrCodePdpColor       string `json:"qrcode_pdpcolor"`
	DotScale             string `json:"dotscale"`
	UseCustomQRColor     bool   `json:"use_custom_qr_color"`
	Theme                string `json:"theme"`
	AcFunLink            string `json:"acfunlink"`
	BiliLink             string `json:"bililink"`
	WeiboLink            string `json:"weibolink"`
	BlogLink             string `json:"bloglink"`
	XiaohongshuLink      string `json:"xiaohongshulink"`
}

type clientSettingsSecurity struct {
	HasPagePassword        bool   `json:"has_page_password"`
	HasAskPassword         bool   `json:"has_ask_password"`
	TOTPEnabled            bool   `json:"totp_enabled"`
	TOTPPending            bool   `json:"totp_pending"`
	ModerationStrictness   string `json:"moderation_strictness"`
	EffectiveStrictness    string `json:"effective_strictness"`
	StrictnessLocked       bool   `json:"strictness_locked"`
	RestrictionLevel       string `json:"restriction_level"`
	HarassmentRegisterOnly bool   `json:"harassment_register_only"`
	BlockWords             string `json:"block_words"`
}

type clientFeatureSettings struct {
	Key           string     `json:"key"`
	Enabled       bool       `json:"enabled"`
	Open          bool       `json:"open"`
	Reason        string     `json:"reason"`
	OpenAt        *time.Time `json:"open_at"`
	CloseAt       *time.Time `json:"close_at"`
	NextOpenAt    *time.Time `json:"next_open_at"`
	LastCloseAt   *time.Time `json:"last_close_at"`
	QuotaLimit    int64      `json:"quota_limit"`
	QuotaCount    int64      `json:"quota_count"`
	QuotaResetAt  *time.Time `json:"quota_reset_at"`
	ScheduleDays  string     `json:"schedule_days"`
	ScheduleStart string     `json:"schedule_start"`
	ScheduleEnd   string     `json:"schedule_end"`
	Mode          string     `json:"mode"`
}

type clientSettingsLimits struct {
	QuestionContentLen   int `json:"question_content_len"`
	AnswerContentLen     int `json:"answer_content_len"`
	FollowUpContentLen   int `json:"followup_content_len"`
	ChatMessageLen       int `json:"chat_message_len"`
	ChatMaxMessages      int `json:"chat_max_messages"`
	DailyMessageLimitMax int `json:"daily_message_limit_max"`
	MaxFollowUpCount     int `json:"max_follow_up_count"`
	MaxTags              int `json:"max_tags"`
	MaxTagLen            int `json:"max_tag_len"`
	MaxBlockWords        int `json:"max_block_words"`
	MaxBlockWordLen      int `json:"max_block_word_len"`
	CustomAnswerLen      int `json:"custom_answer_len"`
	VoteOptionLen        int `json:"vote_option_len"`
	QuotaLimitMax        int `json:"quota_limit_max"`
}

type clientThemeOption struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Swatch string `json:"swatch"`
}

type clientKeyPolicyView struct {
	LifetimeDays int `json:"lifetime_days"`
	MaxActive    int `json:"max_active"`
}

type clientSettings struct {
	Revision        string                           `json:"revision"`
	User            clientSettingsUser               `json:"user"`
	Profile         clientSettingsProfile            `json:"profile"`
	Security        clientSettingsSecurity           `json:"security"`
	Features        map[string]clientFeatureSettings `json:"features"`
	Limits          clientSettingsLimits             `json:"limits"`
	Themes          []clientThemeOption              `json:"themes"`
	ClientKeyPolicy clientKeyPolicyView              `json:"client_key_policy"`
	ServerTime      time.Time                        `json:"server_time"`
}

type clientKeyItem struct {
	ID         uint       `json:"id"`
	DeviceName string     `json:"device_name"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	LastUsedIP string     `json:"last_used_ip"`
	LastUsedUA string     `json:"last_used_ua"`
}

type clientKeysResponse struct {
	Items  []clientKeyItem     `json:"items"`
	Policy clientKeyPolicyView `json:"policy"`
}

type clientKeyFile struct {
	Version int    `json:"version"`
	Server  string `json:"server"`
	Token   string `json:"token"`
	Device  string `json:"device"`
}

func (c *clientAPI) GetSettings(ctx context.Context) (*clientSettings, error) {
	var out clientSettings
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/settings", nil, nil, &out); err != nil {
		return nil, err
	}
	if out.Features == nil {
		out.Features = map[string]clientFeatureSettings{}
	}
	c.rememberRevision("settings", out.Revision)
	return &out, nil
}

func (c *clientAPI) settingsEdit(ctx context.Context, force []bool) (editRequest, error) {
	rev, err := c.ensureRevision(ctx, "settings", func(ctx context.Context) error {
		_, err := c.GetSettings(ctx)
		return err
	})
	if err != nil {
		return editRequest{}, err
	}
	return editRequest{revision: rev, force: editForce(force), cacheKey: "settings"}, nil
}

func (c *clientAPI) UpdateProfile(ctx context.Context, payload map[string]interface{}, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/profile", nil, payload, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) ChangePassword(ctx context.Context, oldPassword, newPassword, code string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/password", nil, map[string]string{
		"old_password": oldPassword, "new_password": newPassword, "code": code,
	}, nil)
}

func (c *clientAPI) UpdateTheme(ctx context.Context, slug string, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/theme", nil, map[string]string{"theme": slug}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateChatSettings(ctx context.Context, maxMessages, dailyLimit int, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/chat", nil, map[string]int{
		"chat_max_messages": maxMessages, "chat_daily_limit": dailyLimit,
	}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateFeature(ctx context.Context, payload map[string]interface{}, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/features/update", nil, payload, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) ResetFeatureQuota(ctx context.Context, feature string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/features/reset-quota", nil, map[string]string{"feature": feature}, nil)
}

func (c *clientAPI) UpdatePagePassword(ctx context.Context, password string, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/page-password", nil, map[string]string{"password": password}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateAskPassword(ctx context.Context, password string, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/ask-password", nil, map[string]string{"password": password}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateHarassment(ctx context.Context, registerOnly bool, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/harassment", nil, map[string]bool{"register_only": registerOnly}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateBlockWords(ctx context.Context, words string, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/block-words", nil, map[string]string{"block_words": words}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateModerationStrictness(ctx context.Context, strictness string, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/moderation-strictness", nil, map[string]string{"strictness": strictness}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) UpdateTags(ctx context.Context, tags string, showInHome bool, force ...bool) error {
	edit, err := c.settingsEdit(ctx, force)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/tags", nil, map[string]interface{}{"tags": tags, "show_in_home": showInHome}, nil, edit); err != nil {
		return err
	}
	return nil
}

func (c *clientAPI) ListClientKeys(ctx context.Context) (*clientKeysResponse, error) {
	var out clientKeysResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/client-keys", nil, nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []clientKeyItem{}
	}
	return &out, nil
}

func (c *clientAPI) CreateClientKey(ctx context.Context, device, password, code string) (*clientKeyFile, error) {
	var out clientKeyFile
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/client-keys", nil, map[string]string{
		"device": device, "password": password, "code": code,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *clientAPI) RevokeClientKey(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/client-keys/%d/revoke", id), nil)
}

func (c *clientAPI) RevokeAllClientKeys(ctx context.Context, password, code string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/client-keys/revoke-all", nil, map[string]string{
		"password": password, "code": code,
	}, nil)
}

func (c *clientAPI) TOTPSetup(ctx context.Context, password, code string) (string, string, error) {
	var out struct {
		Secret          string `json:"secret"`
		ProvisioningURI string `json:"provisioning_uri"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/totp/setup", nil, map[string]string{
		"password": password, "code": code,
	}, &out); err != nil {
		return "", "", err
	}
	return out.Secret, out.ProvisioningURI, nil
}

func (c *clientAPI) TOTPEnable(ctx context.Context, code string) ([]string, error) {
	var out struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/totp/enable", nil, map[string]string{"code": code}, &out); err != nil {
		return nil, err
	}
	return out.RecoveryCodes, nil
}

func (c *clientAPI) TOTPDisable(ctx context.Context, code string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/totp/disable", nil, map[string]string{"code": code}, nil)
}

func (c *clientAPI) TOTPRegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error) {
	var out struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/totp/recovery-codes/regenerate", nil,
		map[string]string{"code": code}, &out); err != nil {
		return nil, err
	}
	return out.RecoveryCodes, nil
}

func (c *clientAPI) Deactivate(ctx context.Context, password, code string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/deactivate", nil, map[string]string{
		"password": password, "code": code,
	}, nil)
}

// ---- votes ----

type clientVoteSummary struct {
	ID              uint       `json:"id"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	Type            string     `json:"type"`
	Status          string     `json:"status"`
	Visibility      string     `json:"visibility"`
	VoterScope      string     `json:"voter_scope"`
	ShowResult      string     `json:"show_result"`
	AllowCustom     bool       `json:"allow_custom"`
	MaxChoices      int        `json:"max_choices"`
	StartAt         *time.Time `json:"start_at"`
	EndAt           *time.Time `json:"end_at"`
	QuotaLimit      int        `json:"quota_limit"`
	LinkToken       string     `json:"link_token"`
	ShareURL        string     `json:"share_url"`
	SubmissionCount int64      `json:"submission_count"`
	OptionCount     int64      `json:"option_count"`
	EffectiveStatus string     `json:"effective_status"`
	RemainingText   string     `json:"remaining_text"`
}

type clientVoteListResponse struct {
	Items      []clientVoteSummary `json:"items"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor"`
}

type clientVoteOption struct {
	ID      uint   `json:"id"`
	Content string `json:"content"`
}

type clientVoteFormField struct {
	ID          uint     `json:"id"`
	FieldType   string   `json:"field_type"`
	Label       string   `json:"label"`
	Required    bool     `json:"required"`
	MaxLength   int      `json:"max_length"`
	Options     []string `json:"options"`
	SortOrder   int      `json:"sort_order"`
	AllowCustom bool     `json:"allow_custom"`
}

type clientVoteDetail struct {
	Revision      string                `json:"revision"`
	Vote          clientVoteSummary     `json:"vote"`
	Options       []clientVoteOption    `json:"options"`
	FormFields    []clientVoteFormField `json:"form_fields"`
	LockedContent bool                  `json:"locked_content"`
	CanEdit       bool                  `json:"can_edit"`
	CanPublish    bool                  `json:"can_publish"`
	CanClose      bool                  `json:"can_close"`
	CanDelete     bool                  `json:"can_delete"`
	MaxOptionLen  int                   `json:"max_option_len"`
	MaxCustomLen  int                   `json:"max_custom_len"`
	CustomMarker  string                `json:"custom_field_marker"`
}

type clientVoteFieldInput struct {
	FieldType   string   `json:"field_type"`
	Label       string   `json:"label"`
	Required    bool     `json:"required"`
	MaxLength   int      `json:"max_length"`
	Options     []string `json:"options,omitempty"`
	AllowCustom bool     `json:"allow_custom,omitempty"`
}

type clientVotePayload struct {
	Title       *string                `json:"title,omitempty"`
	Description *string                `json:"description,omitempty"`
	Type        *string                `json:"type,omitempty"`
	Visibility  *string                `json:"visibility,omitempty"`
	VoterScope  *string                `json:"voter_scope,omitempty"`
	ShowResult  *string                `json:"show_result,omitempty"`
	AllowCustom *bool                  `json:"allow_custom,omitempty"`
	MaxChoices  *int                   `json:"max_choices,omitempty"`
	StartAt     *string                `json:"start_at,omitempty"`
	EndAt       *string                `json:"end_at,omitempty"`
	QuotaLimit  *int                   `json:"quota_limit,omitempty"`
	Options     []string               `json:"options,omitempty"`
	FormFields  []clientVoteFieldInput `json:"form_fields,omitempty"`
	Action      string                 `json:"action,omitempty"`
}

func (c *clientAPI) ListVotes(ctx context.Context, status, cursor string, limit int) (*clientVoteListResponse, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out clientVoteListResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/votes", q, nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []clientVoteSummary{}
	}
	return &out, nil
}

func (c *clientAPI) GetVote(ctx context.Context, id uint) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/client/votes/%d", id), nil, nil, &out); err != nil {
		return nil, err
	}
	normalizeVoteDetail(&out)
	c.rememberRevision(fmt.Sprintf("vote:%d", out.Vote.ID), out.Revision)
	return &out, nil
}

func normalizeVoteDetail(d *clientVoteDetail) {
	if d == nil {
		return
	}
	if d.Options == nil {
		d.Options = []clientVoteOption{}
	}
	if d.FormFields == nil {
		d.FormFields = []clientVoteFormField{}
	}
}

func (c *clientAPI) CreateVote(ctx context.Context, payload clientVotePayload) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/client/votes", nil, payload, &out); err != nil {
		return voteDetailFromDraftError(err, 0)
	}
	normalizeVoteDetail(&out)
	if out.Vote.ID != 0 {
		c.rememberRevision(fmt.Sprintf("vote:%d", out.Vote.ID), out.Revision)
	}
	return &out, nil
}

func (c *clientAPI) UpdateVote(ctx context.Context, id uint, payload clientVotePayload, force ...bool) (*clientVoteDetail, error) {
	var out clientVoteDetail
	rev, err := c.ensureRevision(ctx, fmt.Sprintf("vote:%d", id), func(ctx context.Context) error {
		_, err := c.GetVote(ctx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/client/votes/%d", id), nil, payload, &out, editRequest{revision: rev, force: editForce(force)}); err != nil {
		return voteDetailFromDraftError(err, id)
	}
	normalizeVoteDetail(&out)
	if out.Vote.ID == 0 {
		out.Vote.ID = id
	}
	c.rememberRevision(fmt.Sprintf("vote:%d", out.Vote.ID), out.Revision)
	return &out, nil
}

func (c *clientAPI) PublishVote(ctx context.Context, id uint) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/votes/%d/publish", id), &out); err != nil {
		return voteDetailFromDraftError(err, id)
	}
	normalizeVoteDetail(&out)
	if out.Vote.ID != 0 {
		c.rememberRevision(fmt.Sprintf("vote:%d", out.Vote.ID), out.Revision)
	}
	return &out, nil
}

func (c *clientAPI) CloseVote(ctx context.Context, id uint) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/votes/%d/close", id), &out); err != nil {
		return nil, err
	}
	normalizeVoteDetail(&out)
	if out.Vote.ID != 0 {
		c.rememberRevision(fmt.Sprintf("vote:%d", out.Vote.ID), out.Revision)
	}
	return &out, nil
}

func (c *clientAPI) DeleteVote(ctx context.Context, id uint) error {
	return c.doAction(ctx, fmt.Sprintf("/api/v1/client/votes/%d/delete", id), nil)
}

func (c *clientAPI) VoteResults(ctx context.Context, id uint) (map[string]interface{}, error) {
	var out map[string]interface{}
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/client/votes/%d/results", id), nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// VoteExportCSV 下载服务端导出的投票结果 CSV。与普通 JSON 请求不同，成功响应
// 是附件正文，所以这里保留原始响应而不是交给 JSON 解码。
func (c *clientAPI) VoteExportCSV(ctx context.Context, id uint) ([]byte, error) {
	u := fmt.Sprintf("%s/api/v1/client/votes/%d/export", c.server, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("请求地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "text/csv")
	setClientHeaders(req)
	resp, err := c.doGETWithRateLimitRetry(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("请求超时，请稍后重试")
		}
		var rl *rateLimitRetryError
		if errors.As(err, &rl) {
			return nil, rl
		}
		return nil, errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errClientKeyInvalid
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var payload struct {
			Error string `json:"error"`
		}
		parsed := json.Unmarshal(raw, &payload) == nil
		if resp.StatusCode == http.StatusTooManyRequests {
			msg := rateLimitExhaustedMessage("投票结果 CSV 导出")
			if parsed && strings.TrimSpace(payload.Error) != "" {
				msg += "：" + payload.Error
			}
			return nil, &apiError{Status: resp.StatusCode, Message: msg}
		}
		if parsed && strings.TrimSpace(payload.Error) != "" {
			return nil, &apiError{Status: resp.StatusCode, Message: payload.Error}
		}
		return nil, &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("站点返回 HTTP %d", resp.StatusCode)}
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/csv") {
		return nil, errors.New("站点返回的导出文件格式无效")
	}
	if len(raw) == 0 {
		return nil, errors.New("导出的 CSV 为空")
	}
	return raw, nil
}
