package main

import (
	"bufio"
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

const (
	// notificationPollInterval 降级轮询间隔；服务端按设备密钥限流 60 次/分钟。
	notificationPollInterval = 10 * time.Second
	// sseReconnectBase/Max SSE 断线后重试的退避区间。
	sseReconnectBase = 2 * time.Second
	sseReconnectMax  = 60 * time.Second
	// profileWatchInterval 检测用户切换站点的间隔；不依赖服务端心跳即可重连。
	profileWatchInterval = 5 * time.Second
	// sseIdleTimeout 连续 3 个服务端心跳（25s）周期没有任何字节即判定半开连接，
	// 主动关闭并走轮询/重连退避。任何注释/数据字节都会重置该计时。
	sseIdleTimeout = 75 * time.Second
)

// errClientKeyInvalid 表示服务端明确判定当前设备密钥失效（401）。
// 与普通网络错误区分：只有它能触发本地密钥重置，避免一次网络抖动误删用户密钥。
var errClientKeyInvalid = errors.New("客户端密钥已失效或已撤销")

// errSSEIdleTimeout 表示 SSE 连接在超时窗口内没有收到任何字节（半开连接）。
var errSSEIdleTimeout = errors.New("SSE 心跳超时")

// sseHTTP 是 SSE 长连接专用 client：不能设 Client.Timeout，否则长连接被整体超时切断。
// 仅用 ResponseHeaderTimeout 限制握手阶段，读取阶段由 context 取消控制。
var sseHTTP = &http.Client{
	Transport: func() *http.Transport {
		t := clientTransport.Clone()
		t.ResponseHeaderTimeout = 15 * time.Second
		return t
	}(),
}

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

// clientNotificationAction 保存最近一次已弹出的提问通知，供托盘菜单的
// 「打开最新通知 / 标记已读 / 稍后提醒」使用。仅保存在内存中，不落盘。
type clientNotificationAction struct {
	Server     string
	Token      string
	Target     string
	Title      string
	Body       string
	QuestionID uint
	At         time.Time
}

type notificationPoller struct {
	manager    *profileManager
	stopCh     chan struct{}
	doneCh     chan struct{}
	mu         sync.Mutex
	states     map[string]notificationState
	lastAction *clientNotificationAction

	// cancelStream 取消当前 SSE 连接的 context（Stop 或 profile 切换时触发）。
	cancelStream   context.CancelFunc
	reconnectDelay time.Duration

	// 下列间隔默认取本文件顶部常量；测试可注入更短值以缩短生命周期用例耗时。
	pollInterval  time.Duration
	reconnectBase time.Duration
	reconnectMax  time.Duration
	idleTimeout   time.Duration

	// onInvalidKey 在当前激活密钥被服务端撤销并清理后触发，供原生界面重新加载或回到登录页。
	onInvalidKey func()
}

func startNotificationPoller(manager *profileManager) *notificationPoller {
	return startNotificationPollerWithHook(manager, nil)
}

func startNotificationPollerWithHook(manager *profileManager, onInvalidKey func()) *notificationPoller {
	p := &notificationPoller{
		manager:      manager,
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
		states:       make(map[string]notificationState),
		onInvalidKey: onInvalidKey,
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
	p.mu.Lock()
	cancel := p.cancelStream
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sseHTTP.CloseIdleConnections()
	<-p.doneCh
}

func (p *notificationPoller) isStopped() bool {
	select {
	case <-p.stopCh:
		return true
	default:
		return false
	}
}

// waitOrStop 等待 d，被 Stop 打断时返回 false。
func (p *notificationPoller) waitOrStop(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.stopCh:
		return false
	case <-t.C:
		return true
	}
}

// run 主循环：优先建立 SSE 长连接；不可用时进入降级轮询，并在轮询期间按退避重试 SSE。
func (p *notificationPoller) run() {
	defer close(p.doneCh)
	if p.pollInterval == 0 {
		p.pollInterval = notificationPollInterval
	}
	if p.reconnectBase == 0 {
		p.reconnectBase = sseReconnectBase
	}
	if p.reconnectMax == 0 {
		p.reconnectMax = sseReconnectMax
	}
	for {
		if p.isStopped() {
			return
		}
		key, _ := p.manager.Active()
		if key == nil {
			p.waitOrStop(2 * time.Second)
			continue
		}
		profileKey := notificationProfileKey(key)

		ctx, cancel := context.WithCancel(context.Background())
		p.mu.Lock()
		p.cancelStream = cancel
		p.mu.Unlock()
		// Close 了 stopCh 之后才赋值 cancelStream 的竞态窗口：Stop 读到的 cancel 为 nil，
		// 这里主动取消，避免 runSSESession 的请求永久挂起而拖死 Stop。
		if p.isStopped() {
			cancel()
		}

		// 独立 watcher：用户切换站点时取消当前连接，回到主循环重连到新站点。
		go p.watchProfile(ctx, cancel, profileKey)

		err := p.runSSESession(ctx, key, profileKey)

		// 必须先记录取消状态再调用 cancel()：否则 ctx.Err() 恒为 Canceled，
		// 下面的密钥失效与降级轮询分支永远不可达。
		wasCanceled := ctx.Err() != nil
		cancel()
		p.mu.Lock()
		p.cancelStream = nil
		p.mu.Unlock()

		if wasCanceled {
			// 被 Stop 或 profile 切换取消。
			if p.isStopped() {
				return
			}
			p.reconnectDelay = 0
			continue
		}
		if errors.Is(err, errClientKeyInvalid) {
			p.handleInvalidKey(profileKey)
			p.reconnectDelay = 0
			continue
		}

		// SSE 不可用或断线：进入降级轮询，轮询期间按退避周期重试 SSE。
		if p.reconnectDelay == 0 {
			p.reconnectDelay = p.reconnectBase
		}
		if !p.runPollFallback(profileKey) {
			return
		}
	}
}

func (p *notificationPoller) watchProfile(ctx context.Context, cancel context.CancelFunc, profileKey string) {
	t := time.NewTicker(profileWatchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cur, _ := p.manager.Active()
			if cur == nil || notificationProfileKey(cur) != profileKey {
				cancel()
				return
			}
		}
	}
}

// runSSESession 维持单个 profile 的 SSE 会话，直到连接结束、出错或被取消。
func (p *notificationPoller) runSSESession(ctx context.Context, key *keyFile, profileKey string) error {
	st, known := p.getState(profileKey)
	// 先建立基线，再带 Last-Event-ID 建 SSE：建连前/基线请求后到达的新提问
	// 由服务端 after=基线ID 补发；基线失败则不建 SSE，走降级轮询重新建立。
	// 显式 Last-Event-ID: 0 也补发，覆盖「空基线 -> 第一道提问」竞态。
	if !known || !st.initialized {
		if err := p.baseline(key, profileKey); err != nil {
			return err
		}
		st, known = p.getState(profileKey)
		if !known || !st.initialized {
			return errors.New("通知基线未建立")
		}
	}
	lastID := st.lastID
	resp, err := openNotificationStream(ctx, key.Server, key.Token, lastID)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	timeout := p.idleTimeout
	if timeout <= 0 {
		timeout = sseIdleTimeout
	}
	return iterSSEFramesWithIdleTimeout(ctx, resp.Body, timeout, func(frame sseFrame) {
		if ctx.Err() != nil || p.isStopped() {
			return
		}
		var summary clientNotificationSummary
		if json.Unmarshal([]byte(frame.data), &summary) != nil {
			return
		}
		cur, _ := p.getState(profileKey)
		if summary.Count > 0 && summary.Latest != nil && summary.Latest.ID > cur.lastID {
			p.notifyAndAdvance(key, profileKey, &summary, cur)
		} else if summary.LatestID < cur.lastID {
			// 站点数据重建导致 ID 回退，同步基线。
			p.setState(profileKey, notificationState{initialized: true, lastID: summary.LatestID})
		}
	})
}

// runPollFallback 降级轮询：按 interval 拉摘要，并在 reconnectDelay 到期时返回 true 触发 SSE 重试。
// 返回 false 表示 Stop。
func (p *notificationPoller) runPollFallback(profileKey string) bool {
	nextRetry := time.Now().Add(p.reconnectDelay)
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()
	for {
		cur, _ := p.manager.Active()
		if cur == nil || notificationProfileKey(cur) != profileKey {
			p.reconnectDelay = 0
			return true
		}
		if !time.Now().Before(nextRetry) {
			if p.reconnectDelay < p.reconnectMax {
				p.reconnectDelay *= 2
				if p.reconnectDelay > p.reconnectMax {
					p.reconnectDelay = p.reconnectMax
				}
			}
			return true
		}
		p.pollOnce()
		select {
		case <-p.stopCh:
			return false
		case <-ticker.C:
		}
	}
}

// pollOnce 走轮询端点拉一次摘要（降级路径，也是 SSE 基线建立路径）。
func (p *notificationPoller) pollOnce() {
	key, _ := p.manager.Active()
	if key == nil {
		return
	}
	profileKey := notificationProfileKey(key)
	st, known := p.getState(profileKey)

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
		p.notifyAndAdvance(key, profileKey, summary, st)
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

// baseline 强制跑一次不带 after 的基线请求；失败返回错误，不得用未初始化的 0 当基线。
func (p *notificationPoller) baseline(key *keyFile, profileKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	summary, err := pollClientNotifications(ctx, key.Server, key.Token, nil)
	if err != nil {
		return err
	}
	if summary == nil {
		return errors.New("通知基线响应为空")
	}
	p.setState(profileKey, notificationState{initialized: true, lastID: summary.LatestID})
	return nil
}

// notifyAndAdvance 弹桌面通知并把基线推进到最新 ID。轮询与 SSE 共用。
func (p *notificationPoller) notifyAndAdvance(key *keyFile, profileKey string, summary *clientNotificationSummary, st notificationState) {
	title, body := formatQuestionNotification(summary)
	target := ""
	if summary.Latest.Link != "" {
		target = strings.TrimRight(key.Server, "/") + summary.Latest.Link
	}
	action := &clientNotificationAction{
		Server:     key.Server,
		Token:      key.Token,
		Target:     target,
		Title:      title,
		Body:       body,
		QuestionID: summary.Latest.ID,
		At:         time.Now(),
	}
	p.mu.Lock()
	p.lastAction = action
	p.mu.Unlock()
	notifyDesktopWithClick(title, body, target)
	nextID := summary.LatestID
	if summary.Latest.ID > nextID {
		nextID = summary.Latest.ID
	}
	p.setState(profileKey, notificationState{initialized: true, lastID: nextID})
}

func (p *notificationPoller) getState(key string) (notificationState, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.states[key]
	return st, ok
}

func (p *notificationPoller) setState(key string, st notificationState) {
	p.mu.Lock()
	p.states[key] = st
	p.mu.Unlock()
}

func (p *notificationPoller) latestAction() *clientNotificationAction {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastAction == nil {
		return nil
	}
	copyValue := *p.lastAction
	return &copyValue
}

// handleInvalidKey 处理服务端明确判定的密钥失效：清掉本地失效配置、通知用户，
// 并移除该 profile 的轮询基线，使失效密钥不再被后续周期反复轮询。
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
	if p.onInvalidKey != nil {
		p.onInvalidKey()
	}
}

func notificationProfileKey(key *keyFile) string {
	profileKey := strings.TrimSpace(key.ID)
	if profileKey == "" {
		profileKey = key.Server + "|" + key.Token
	}
	return profileKey
}

// openNotificationStream 建立 SSE 长连接。设备密钥只进 header，不进 URL。
func openNotificationStream(ctx context.Context, server, token string, lastID uint) (*http.Response, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" || token == "" {
		return nil, errors.New("缺少站点信息")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/api/v1/client/notifications/stream", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	// 基线建立后即使为 0 也显式发送：服务端用它补发「空基线后、订阅前」
	// 到达的第一道提问；不会让首连接把历史提问当新通知弹出。
	req.Header.Set("Last-Event-ID", strconv.FormatUint(uint64(lastID), 10))
	setClientHeaders(req)
	resp, err := sseHTTP.Do(req)
	if err != nil {
		return nil, errors.New("网络不可用或站点无法访问")
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, errClientKeyInvalid
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("SSE 不可用（HTTP %d）", resp.StatusCode)
	}
	return resp, nil
}

type sseFrame struct {
	id   uint
	data string
}

// iterSSEFrames 解析 SSE 帧：空行结束一帧，":" 开头是心跳注释。
func iterSSEFrames(scanner *bufio.Scanner, emit func(sseFrame)) error {
	var id uint
	var dataLines []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(dataLines) > 0 {
				emit(sseFrame{id: id, data: strings.Join(dataLines, "\n")})
			}
			id = 0
			dataLines = nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			n, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64)
			id = uint(n)
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	return scanner.Err()
}

// sseActivityReader 把任意一次 Read 返回的字节（包括 ": keepalive" 心跳）上报给 watchdog。
type sseActivityReader struct {
	r        io.Reader
	activity chan<- struct{}
}

func (r *sseActivityReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		select {
		case r.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

// iterSSEFramesWithIdleTimeout 在读取协程之外做空闲计时；一旦超过 idle 没收到
// 任何字节（含心跳注释），关闭 body 解除阻塞并返回 errSSEIdleTimeout。
func iterSSEFramesWithIdleTimeout(ctx context.Context, body io.ReadCloser, idle time.Duration, emit func(sseFrame)) error {
	if idle <= 0 {
		idle = sseIdleTimeout
	}
	activity := make(chan struct{}, 1)
	frames := make(chan sseFrame, 32)
	framesDone := make(chan struct{})
	errCh := make(chan error, 1)
	readCtx, cancelRead := context.WithCancel(ctx)
	go func() {
		defer close(framesDone)
		scanner := bufio.NewScanner(&sseActivityReader{r: body, activity: activity})
		scanner.Buffer(make([]byte, 0, 4096), 1<<20)
		errCh <- iterSSEFrames(scanner, func(frame sseFrame) {
			select {
			case frames <- frame:
			case <-readCtx.Done():
			}
		})
	}()
	defer func() {
		cancelRead()
		_ = body.Close()
		<-framesDone
	}()

	timer := time.NewTimer(idle)
	defer timer.Stop()
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idle)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-activity:
			resetTimer()
		case frame := <-frames:
			resetTimer()
			emit(frame)
		case err := <-errCh:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		case <-timer.C:
			return errSSEIdleTimeout
		}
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
