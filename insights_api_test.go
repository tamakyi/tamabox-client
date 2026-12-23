package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInsightsAPIParsing(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"lang":"zh-CN","has_views":true,"since":"2026-12-01T00:00:00+08:00",
			"today":{"pv":3,"uv":2,"questions":1,"answers":1},
			"week":{"pv":9,"uv":5,"questions":2,"answers":1,"has_prev":true,"prev_pv":10,"delta":-10,"has_delta":true},
			"month":{"pv":20,"uv":10,"questions":4,"answers":3},
			"all":{"pv":99,"uv":30,"questions":10,"answers":8},
			"days":[{"key":"2026-12-22","label":"12-22","pv":3,"uv":2,"questions":1,"answers":1,"pv_height":100,"q_height":50}],
			"hours":[{"hour":20,"n":3,"height":100}],
			"peak_hour":20,"peak_hour_n":3,"funnel":{"total":10,"answered":8,"read_only":1,"unread":1,"private":2,"anonymous":3,"pinned":1,"replied_in_24h":5,"avg_reply_hour":1.5},
			"conversion":10,"answer_rate":80,"fast_reply":50,"best_day":{"key":"2026-12-20","label":"12-20","pv":12,"uv":5,"questions":2,"answers":2},
			"answer_rate_text":"80%","conclusions":["回答率不错。"]
		}`))
	}))
	defer srv.Close()
	api := &clientAPI{server: srv.URL, token: "tbk", hc: srv.Client()}
	got, err := api.Insights(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/client/insights" {
		t.Fatalf("path=%q", gotPath)
	}
	if !got.HasViews || got.Today.PV != 3 || got.All.Questions != 10 || got.Week.Delta != -10 || !got.Week.HasDelta {
		t.Fatalf("parsed insights = %+v", got)
	}
	if got.Funnel == nil || got.Funnel.Answered != 8 || got.Funnel.AvgReplyHour != 1.5 {
		t.Fatalf("funnel=%+v", got.Funnel)
	}
	if got.AnswerRateText != "80%" || got.PeakHour != 20 || got.PeakHourN != 3 || len(got.Days) != 1 || len(got.Hours) != 1 {
		t.Fatalf("metrics = %+v", got)
	}
	if got.BestDay == nil || got.BestDay.Questions != 2 || len(got.Conclusions) != 1 {
		t.Fatalf("best day/conclusions = %+v / %v", got.BestDay, got.Conclusions)
	}
}
