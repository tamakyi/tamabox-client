package main

import (
	"context"
	"net/http"
	"time"
)

type clientInsightWindow struct {
	PV        int64   `json:"pv"`
	UV        int64   `json:"uv"`
	Questions int64   `json:"questions"`
	Answers   int64   `json:"answers"`
	PrevPV    int64   `json:"prev_pv"`
	HasPrev   bool    `json:"has_prev"`
	Delta     float64 `json:"delta"`
	HasDelta  bool    `json:"has_delta"`
}

type clientInsightDay struct {
	Key       string  `json:"key"`
	Label     string  `json:"label"`
	Weekday   string  `json:"weekday"`
	PV        int64   `json:"pv"`
	UV        int64   `json:"uv"`
	Questions int64   `json:"questions"`
	Answers   int64   `json:"answers"`
	PVHeight  float64 `json:"pv_height"`
	UVHeight  float64 `json:"uv_height"`
	QHeight   float64 `json:"q_height"`
	IsToday   bool    `json:"is_today"`
	IsEmpty   bool    `json:"is_empty"`
}

type clientInsightHour struct {
	Hour   int     `json:"hour"`
	N      int64   `json:"n"`
	Height float64 `json:"height"`
}

type clientInsightFunnel struct {
	Total          int64      `json:"total"`
	Answered       int64      `json:"answered"`
	ReadOnly       int64      `json:"read_only"`
	Unread         int64      `json:"unread"`
	Private        int64      `json:"private"`
	Anonymous      int64      `json:"anonymous"`
	Pinned         int64      `json:"pinned"`
	RepliedIn24h   int64      `json:"replied_in_24h"`
	AvgReplyHour   float64    `json:"avg_reply_hour"`
	LastQuestionAt *time.Time `json:"last_question_at"`
	LastAnswerAt   *time.Time `json:"last_answer_at"`
}

type clientInsights struct {
	Lang           string               `json:"lang"`
	HasViews       bool                 `json:"has_views"`
	Since          time.Time            `json:"since"`
	Today          clientInsightWindow  `json:"today"`
	Week           clientInsightWindow  `json:"week"`
	Month          clientInsightWindow  `json:"month"`
	All            clientInsightWindow  `json:"all"`
	Days           []clientInsightDay   `json:"days"`
	Hours          []clientInsightHour  `json:"hours"`
	PeakHour       int                  `json:"peak_hour"`
	PeakHourN      int64                `json:"peak_hour_n"`
	Funnel         *clientInsightFunnel `json:"funnel"`
	Conversion     float64              `json:"conversion"`
	AnswerRate     float64              `json:"answer_rate"`
	FastReply      float64              `json:"fast_reply"`
	BestDay        *clientInsightDay    `json:"best_day"`
	AnswerRateText string               `json:"answer_rate_text"`
	Conclusions    []string             `json:"conclusions"`
}

// Insights 读取当前设备密钥所属箱主的私有数据面板。服务端直接返回 Page JSON，
// 不经 code/data 包装；字段名与 internal/insights.Page 的 json tag 保持一致。
func (c *clientAPI) Insights(ctx context.Context) (*clientInsights, error) {
	var out clientInsights
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/client/insights", nil, nil, &out); err != nil {
		return nil, err
	}
	if out.Days == nil {
		out.Days = []clientInsightDay{}
	}
	if out.Hours == nil {
		out.Hours = []clientInsightHour{}
	}
	if out.Conclusions == nil {
		out.Conclusions = []string{}
	}
	if out.Funnel == nil {
		out.Funnel = &clientInsightFunnel{}
	}
	if len(out.Days) > 30 {
		out.Days = out.Days[len(out.Days)-30:]
	}
	if len(out.Hours) > 24 {
		out.Hours = out.Hours[:24]
	}
	return &out, nil
}
