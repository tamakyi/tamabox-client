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
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 原生客户端 JSON API 客户端（/api/v1/client/**）。
// 全部用设备密钥（Authorization: Bearer）鉴权，不依赖 WebView / session / CSRF。

type apiError struct {
	Status  int
	Message string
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

type clientAPI struct {
	server string
	token  string
	hc     *http.Client
}

func newClientAPI(key *keyFile) *clientAPI {
	return &clientAPI{
		server: strings.TrimRight(strings.TrimSpace(key.Server), "/"),
		token:  strings.TrimSpace(key.Token),
		hc:     &http.Client{Timeout: 20 * time.Second, Transport: clientTransport},
	}
}

func (c *clientAPI) request(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, out interface{}) error {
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

	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("请求超时，请稍后重试")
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
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			if strings.TrimSpace(payload.Error) != "" {
				return &apiError{Status: resp.StatusCode, Message: payload.Error}
			}
			// 公开 AJAX 接口（例如 /api/v1/explore）沿用 code/message 错误体，
			// 原生 /api/v1/client/** 使用 error；两者都透传服务端给用户看的文案。
			if strings.TrimSpace(payload.Message) != "" {
				return &apiError{Status: resp.StatusCode, Message: payload.Message}
			}
		}
		return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("站点返回 HTTP %d", resp.StatusCode)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("站点返回的数据格式无效")
		}
	}
	return nil
}

func (c *clientAPI) doJSON(ctx context.Context, method, path string, query url.Values, payload interface{}, out interface{}) error {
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
	return c.request(ctx, method, path, query, body, contentType, out)
}

func (c *clientAPI) doAction(ctx context.Context, path string, out interface{}) error {
	return c.request(ctx, http.MethodPost, path, nil, nil, "", out)
}

func (c *clientAPI) doMultipart(ctx context.Context, method, path string, fields map[string]string, fileField, filePath string, out interface{}) error {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return errors.New("请求数据编码失败")
		}
	}
	if fileField != "" && filePath != "" {
		f, err := os.Open(filePath)
		if err != nil {
			return errors.New("无法读取选择的图片：" + err.Error())
		}
		part, err := mw.CreateFormFile(fileField, filepath.Base(filePath))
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
	return c.request(ctx, method, path, nil, &buf, mw.FormDataContentType(), out)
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
	CreatedAt time.Time `json:"created_at"`
}

type clientQuestionDetail struct {
	ID            uint                 `json:"id"`
	Content       string               `json:"content"`
	Answer        string               `json:"answer"`
	IsAnswered    bool                 `json:"is_answered"`
	IsRead        bool                 `json:"is_read"`
	IsPrivate     bool                 `json:"is_private"`
	IsPinned      bool                 `json:"is_pinned"`
	ReportCount   int64                `json:"report_count"`
	CreatedAt     time.Time            `json:"created_at"`
	AnsweredAt    *time.Time           `json:"answered_at"`
	AskImages     []string             `json:"ask_images"`
	AnswerImages  []string             `json:"answer_images"`
	FollowUps     []clientFollowUpItem `json:"follow_ups"`
	FollowUpLimit int                  `json:"follow_up_limit"`
	NextUnreadID  uint                 `json:"next_unread_id"`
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

func (c *clientAPI) AnswerQuestion(ctx context.Context, id uint, answer, imagePath string) (string, *clientQuestionDetail, error) {
	path := fmt.Sprintf("/api/v1/client/questions/%d/answer", id)
	var out clientQuestionDetailResponse
	var err error
	if imagePath != "" {
		err = c.doMultipart(ctx, http.MethodPost, path, map[string]string{"answer": answer}, "image", imagePath, &out)
	} else {
		err = c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"answer": answer}, &out)
	}
	if err != nil {
		return "", nil, err
	}
	normalizeQuestionDetail(&out.Question)
	return out.Message, &out.Question, nil
}

func (c *clientAPI) AnswerFollowUp(ctx context.Context, questionID, followUpID uint, answer string) (string, *clientQuestionDetail, error) {
	path := fmt.Sprintf("/api/v1/client/questions/%d/follow-ups/%d/answer", questionID, followUpID)
	var out clientQuestionDetailResponse
	if err := c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"answer": answer}, &out); err != nil {
		return "", nil, err
	}
	normalizeQuestionDetail(&out.Question)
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
	return &out, nil
}

func (c *clientAPI) UpdateProfile(ctx context.Context, payload map[string]interface{}) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/profile", nil, payload, nil)
}

func (c *clientAPI) ChangePassword(ctx context.Context, oldPassword, newPassword, code string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/password", nil, map[string]string{
		"old_password": oldPassword, "new_password": newPassword, "code": code,
	}, nil)
}

func (c *clientAPI) UpdateTheme(ctx context.Context, slug string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/theme", nil, map[string]string{"theme": slug}, nil)
}

func (c *clientAPI) UpdateChatSettings(ctx context.Context, maxMessages, dailyLimit int) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/chat", nil, map[string]int{
		"chat_max_messages": maxMessages, "chat_daily_limit": dailyLimit,
	}, nil)
}

func (c *clientAPI) UpdateFeature(ctx context.Context, payload map[string]interface{}) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/features/update", nil, payload, nil)
}

func (c *clientAPI) ResetFeatureQuota(ctx context.Context, feature string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/features/reset-quota", nil, map[string]string{"feature": feature}, nil)
}

func (c *clientAPI) UpdatePagePassword(ctx context.Context, password string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/page-password", nil, map[string]string{"password": password}, nil)
}

func (c *clientAPI) UpdateAskPassword(ctx context.Context, password string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/ask-password", nil, map[string]string{"password": password}, nil)
}

func (c *clientAPI) UpdateHarassment(ctx context.Context, registerOnly bool) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/harassment", nil, map[string]bool{"register_only": registerOnly}, nil)
}

func (c *clientAPI) UpdateBlockWords(ctx context.Context, words string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/block-words", nil, map[string]string{"block_words": words}, nil)
}

func (c *clientAPI) UpdateModerationStrictness(ctx context.Context, strictness string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/security/moderation-strictness", nil, map[string]string{"strictness": strictness}, nil)
}

func (c *clientAPI) UpdateTags(ctx context.Context, tags string, showInHome bool) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/client/settings/tags", nil, map[string]interface{}{"tags": tags, "show_in_home": showInHome}, nil)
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
		return nil, err
	}
	normalizeVoteDetail(&out)
	return &out, nil
}

func (c *clientAPI) UpdateVote(ctx context.Context, id uint, payload clientVotePayload) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/client/votes/%d", id), nil, payload, &out); err != nil {
		return nil, err
	}
	normalizeVoteDetail(&out)
	return &out, nil
}

func (c *clientAPI) PublishVote(ctx context.Context, id uint) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/votes/%d/publish", id), &out); err != nil {
		return nil, err
	}
	normalizeVoteDetail(&out)
	return &out, nil
}

func (c *clientAPI) CloseVote(ctx context.Context, id uint) (*clientVoteDetail, error) {
	var out clientVoteDetail
	if err := c.doAction(ctx, fmt.Sprintf("/api/v1/client/votes/%d/close", id), &out); err != nil {
		return nil, err
	}
	normalizeVoteDetail(&out)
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
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("请求超时，请稍后重试")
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
		if json.Unmarshal(raw, &payload) == nil && strings.TrimSpace(payload.Error) != "" {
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
