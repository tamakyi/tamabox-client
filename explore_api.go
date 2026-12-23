package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 探索接口是公开接口 /api/v1/explore（及已有的 /api/v1/explore/random），
// 返回格式与网页 AJAX 接口一致：{code, data, message}。这里保留原始响应
// 字段名，避免客户端自己造一套 DTO 与服务端漂移。

type clientExploreUser struct {
	ID       uint     `json:"id"`
	Name     string   `json:"name"`
	Domain   string   `json:"domain"`
	Avatar   string   `json:"avatar"`
	Intro    string   `json:"intro"`
	TagList  []string `json:"tag_list"`
	TagColor []string `json:"tag_color"`
}

type clientExploreVote struct {
	ID        uint      `json:"id"`
	Title     string    `json:"title"`
	Type      string    `json:"type"`
	LinkToken string    `json:"link_token"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

type clientExploreFilter struct {
	Query string
	Sort  string // latest 或 oldest；其他值由服务端按 latest 处理
	Page  int
}

type clientExploreData struct {
	Users          []clientExploreUser `json:"users"`
	Keyword        string              `json:"keyword"`
	Sort           string              `json:"sort"`
	Page           int                 `json:"page"`
	PageSize       int                 `json:"page_size"`
	Total          int64               `json:"total"`
	TotalPages     int                 `json:"total_pages"`
	HasPrev        bool                `json:"has_prev"`
	HasNext        bool                `json:"has_next"`
	HotTags        []string            `json:"hot_tags"`
	RecommendUsers []clientExploreUser `json:"recommend_users"`
	HotVotes       []clientExploreVote `json:"hot_votes"`
	AllVotes       []clientExploreVote `json:"all_votes"`
}

// exploreAPIEnvelope 只用于公开 AJAX 接口的 code/data/message 包装；原生
// /api/v1/client/** 接口不使用这层包装，所以不要把它放进通用 doJSON 逻辑。
type exploreAPIEnvelope struct {
	Code    int             `json:"code"`
	Data    json.RawMessage `json:"data"`
	Message string          `json:"message"`
}

func (c *clientAPI) doExploreEnvelope(ctx context.Context, path string, query url.Values, out interface{}) error {
	var env exploreAPIEnvelope
	if err := c.doJSON(ctx, http.MethodGet, path, query, nil, &env); err != nil {
		return err
	}
	if env.Code != 0 {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = fmt.Sprintf("站点返回错误码 %d", env.Code)
		}
		return &apiError{Status: http.StatusOK, Message: msg}
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return errors.New("站点返回的数据格式无效")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return errors.New("站点返回的数据格式无效")
	}
	return nil
}

func normalizeExploreUser(u *clientExploreUser) {
	if u == nil {
		return
	}
	if u.TagList == nil {
		u.TagList = []string{}
	}
	if u.TagColor == nil {
		u.TagColor = []string{}
	}
}

func normalizeExploreUsers(users []clientExploreUser) []clientExploreUser {
	if users == nil {
		users = []clientExploreUser{}
	}
	for i := range users {
		normalizeExploreUser(&users[i])
	}
	return users
}

// Explore 获取探索页的用户搜索/推荐/热门标签/公开投票数据。分页、排序与筛选
// 参数和服务端 HTML 探索页相同；服务端负责白名单校验与 page 上限钳制。
func (c *clientAPI) Explore(ctx context.Context, f clientExploreFilter) (*clientExploreData, error) {
	q := url.Values{}
	if kw := strings.TrimSpace(f.Query); kw != "" {
		q.Set("q", kw)
	}
	if f.Sort == "oldest" || f.Sort == "latest" {
		q.Set("sort", f.Sort)
	}
	if f.Page > 1 {
		q.Set("page", strconv.Itoa(f.Page))
	}
	var out clientExploreData
	if err := c.doExploreEnvelope(ctx, "/api/v1/explore", q, &out); err != nil {
		return nil, err
	}
	out.Users = normalizeExploreUsers(out.Users)
	out.RecommendUsers = normalizeExploreUsers(out.RecommendUsers)
	if out.HotTags == nil {
		out.HotTags = []string{}
	}
	if out.HotVotes == nil {
		out.HotVotes = []clientExploreVote{}
	}
	if out.AllVotes == nil {
		out.AllVotes = []clientExploreVote{}
	}
	if out.PageSize <= 0 {
		out.PageSize = 20
	}
	if out.Page <= 0 {
		out.Page = 1
	}
	if out.Sort == "" {
		out.Sort = "latest"
	}
	return &out, nil
}

// ExploreRandom 返回「换一批」随机推荐用户。沿用服务端已有随机接口，不复用
// 首屏 RecommendUsers，保证用户点击换一批时能拿到新鲜结果。
func (c *clientAPI) ExploreRandom(ctx context.Context) ([]clientExploreUser, error) {
	var users []clientExploreUser
	if err := c.doExploreEnvelope(ctx, "/api/v1/explore/random", nil, &users); err != nil {
		return nil, err
	}
	return normalizeExploreUsers(users), nil
}
