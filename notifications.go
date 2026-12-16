package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// notificationPollInterval 客户端轮询新提问的间隔；服务端单端点限流 60 次/分钟。
const notificationPollInterval = 10 * time.Second

// errClientKeyInvalid 表示服务端明确判定当前设备密钥失效（401）。
// 与普通网络错误区分：只有它能触发本地密钥重置，避免一次网络抖动误删用户密钥。
var errClientKeyInvalid = errors.New("客户端密钥已失效或已撤销")

type clientNotificationItem struct {
	ID        uint   `json:"id"`
	Content   string `json:"content"`
	IsPrivate bool   `json:"is_private"`
	Link      string `json:"link"`
}

type clientNotificationSummary struct {
	LatestID uint                    `json:"latest_id"`
	Count    int64                   `json:"count"`
	Latest   *clientNotificationItem `json:"latest"`
}

type notificationState struct {
	initialized bool
	lastID      uint
}

type notificationPoller struct {
	manager *profileManager
	stopCh  chan struct{}
	doneCh  chan struct{}
	mu      sync.Mutex
	states  map[string]notificationState
}

func startNotificationPoller(manager *profileManager) *notificationPoller {
	p := &notificationPoller{
		manager: manager,
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
		states:  make(map[string]notificationState),
	}
	go p.run()
	return p
}

func (p *notificationPoller) Stop() {
	select {
	case <-p.stopCh:
		return
	default:
		close(p.stopCh)
	}
	<-p.doneCh
}

func (p *notificationPoller) run() {
	defer close(p.doneCh)
	p.pollOnce()
	ticker := time.NewTicker(notificationPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.pollOnce()
		}
	}
}

func (p *notificationPoller) pollOnce() {
	key, _ := p.manager.Active()
	if key == nil {
		return
	}
	profileKey := strings.TrimSpace(key.ID)
	if profileKey == "" {
		profileKey = key.Server + "|" + key.Token
	}
	p.mu.Lock()
	st, known := p.states[profileKey]
	p.mu.Unlock()

	var after *uint
	if known && st.initialized {
		v := st.lastID
		after = &v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	summary, err := pollClientNotifications(ctx, key.Server, key.Token, after)
	if errors.Is(err, errClientKeyInvalid) {
		p.handleInvalidKey(profileKey)
		return
	}
	if err != nil || summary == nil {
		return
	}

	if after == nil {
		// 首次轮询只建立基线，把已有历史提问视为已读，避免启动即弹一堆旧通知。
		p.setState(profileKey, notificationState{initialized: true, lastID: summary.LatestID})
		return
	}

	if summary.Count > 0 && summary.Latest != nil && summary.Latest.ID > st.lastID {
		title, body := formatQuestionNotification(summary)
		target := ""
		if summary.Latest.Link != "" {
			target = strings.TrimRight(key.Server, "/") + summary.Latest.Link
		}
		notifyDesktopWithClick(title, body, target)
		nextID := summary.LatestID
		if summary.Latest.ID > nextID {
			nextID = summary.Latest.ID
		}
		p.setState(profileKey, notificationState{initialized: true, lastID: nextID})
		return
	}
	if summary.Count > 0 && summary.Latest == nil {
		// 服务端两次查询之间刚好有新提问到达的极小窗口：保留旧基线，下个周期重试。
		return
	}
	if summary.LatestID < st.lastID {
		// 站点数据被清理/重建后 ID 回退，同步基线避免一直等不到新通知。
		p.setState(profileKey, notificationState{initialized: true, lastID: summary.LatestID})
	}
}

func (p *notificationPoller) setState(key string, st notificationState) {
	p.mu.Lock()
	p.states[key] = st
	p.mu.Unlock()
}

// handleInvalidKey 处理服务端明确判定的密钥失效：清掉本地失效配置、通知用户，
// 并移除该 profile 的轮询基线，使失效密钥不再被后续周期反复轮询。
// 复用本地引导服务同一个 manager，保证内存状态与引导页一致。
func (p *notificationPoller) handleInvalidKey(profileKey string) {
	if err := p.manager.ResetActive(); err != nil {
		return
	}
	p.mu.Lock()
	delete(p.states, profileKey)
	p.mu.Unlock()
	if key, _ := p.manager.Active(); key == nil {
		notifyDesktop(appTitle, "客户端登录已失效，请重新导入密钥或扫码登录。")
	} else {
		notifyDesktop(appTitle, "当前站点登录已失效，已切换到其他站点。")
	}
}

func pollClientNotifications(ctx context.Context, server, token string, after *uint) (*clientNotificationSummary, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" || token == "" {
		return nil, errors.New("缺少站点信息")
	}
	form := url.Values{"token": {token}}
	if after != nil {
		form.Set("after", strconv.FormatUint(uint64(*after), 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/v1/client/notifications", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return nil, errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errClientKeyInvalid
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("站点返回 HTTP %d", resp.StatusCode)
	}
	var out clientNotificationSummary
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("站点返回的通知结果无效")
	}
	return &out, nil
}

func formatQuestionNotification(summary *clientNotificationSummary) (string, string) {
	content := ""
	if summary.Latest != nil {
		content = strings.TrimSpace(summary.Latest.Content)
	}
	if content == "" {
		content = "（无文字内容）"
	}
	if summary.Count > 1 {
		return fmt.Sprintf("%s · 收到 %d 条新提问", appTitle, summary.Count), "最新一条：" + content
	}
	if summary.Latest != nil && summary.Latest.IsPrivate {
		return appTitle + " · 新的私密提问", content
	}
	return appTitle + " · 收到新提问", content
}
