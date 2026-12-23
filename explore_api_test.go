package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExploreAPIWrapper(t *testing.T) {
	var gotQuery, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/explore" {
			data := map[string]interface{}{
				"users": []map[string]interface{}{{
					"id": 7, "name": "箱主", "domain": "abc", "avatar": "https://cdn/a.png", "intro": "hi",
					"tag_list": []string{"日常"}, "tag_color": []string{"uk-label-success"},
				}},
				"keyword": "日常", "sort": "oldest", "page": 2, "page_size": 20, "total": 21, "total_pages": 2,
				"has_prev": true, "has_next": false, "hot_tags": []string{"日常"},
				"recommend_users": nil, "hot_votes": nil, "all_votes": nil,
			}
			raw, _ := json.Marshal(map[string]interface{}{"code": 0, "data": data, "message": "success"})
			_, _ = w.Write(raw)
			return
		}
		if r.URL.Path == "/api/v1/explore/random" {
			raw, _ := json.Marshal(map[string]interface{}{"code": 0, "data": []map[string]interface{}{{"id": 8, "name": "随机", "domain": "rnd", "avatar": "", "intro": "", "tag_list": nil, "tag_color": nil}}, "message": "success"})
			_, _ = w.Write(raw)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	api := &clientAPI{server: srv.URL, token: "tbk", hc: srv.Client()}
	data, err := api.Explore(context.Background(), clientExploreFilter{Query: " 日常 ", Sort: "oldest", Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/explore" || gotQuery != "page=2&q=%E6%97%A5%E5%B8%B8&sort=oldest" {
		t.Fatalf("request path=%q query=%q", gotPath, gotQuery)
	}
	if len(data.Users) != 1 || data.Users[0].Name != "箱主" || data.Total != 21 || data.TotalPages != 2 || data.Page != 2 {
		t.Fatalf("users=%+v page=%d total=%d", data.Users, data.Page, data.Total)
	}
	if data.RecommendUsers == nil || data.HotVotes == nil || data.AllVotes == nil || data.HotTags == nil {
		t.Fatalf("empty slices should be normalized: %+v", data)
	}
	if data.RecommendUsers == nil || len(data.RecommendUsers) != 0 {
		t.Fatalf("recommend users should be empty slice, got %#v", data.RecommendUsers)
	}
	users, err := api.ExploreRandom(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 || users[0].Name != "随机" || users[0].TagList == nil || users[0].TagColor == nil {
		t.Fatalf("random users = %+v", users)
	}
}

func TestExploreAPIEnvelopeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":50000,"message":"读取探索数据失败","data":null}`))
	}))
	defer srv.Close()
	api := &clientAPI{server: srv.URL, token: "tbk", hc: srv.Client()}
	if _, err := api.Explore(context.Background(), clientExploreFilter{}); err == nil || err.Error() != "读取探索数据失败" {
		t.Fatalf("envelope error = %v", err)
	}
}
