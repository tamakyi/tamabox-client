//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
)

type conversationModel struct {
	walk.TableModelBase
	rows []clientConversationListItem
	list *uiList
}

func (m *conversationModel) RowCount() int { return len(m.rows) }

func (m *conversationModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	it := m.rows[row]
	switch col {
	case 0:
		msg := oneLine(it.FirstMessage)
		if msg == "" {
			return "（无文字消息）"
		}
		return msg
	case 1:
		return fmt.Sprintf("%d/%d", it.MessageCount, it.MaxMessages)
	case 2:
		if it.IsBlocked {
			return "已拉黑"
		}
		if it.IsClosed {
			return "已关闭"
		}
		return "正常"
	case 3:
		return it.CreatedAt.Local().Format("01-02 15:04")
	}
	return ""
}

func (m *conversationModel) setRows(rows []clientConversationListItem) {
	m.rows = append([]clientConversationListItem(nil), rows...)
	if m.list != nil {
		items := make([]uiListItem, 0, len(m.rows))
		for _, it := range m.rows {
			msg := oneLine(it.FirstMessage)
			if msg == "" {
				msg = "（无文字消息）"
			}
			status, tone := "进行中", uiChipSuccess
			if it.IsBlocked {
				status, tone = "已拉黑", uiChipDanger
			} else if it.IsClosed {
				status, tone = "已关闭", uiChipNeutral
			}
			items = append(items, uiListItem{
				Kicker:   "私聊",
				Title:    msg,
				Trailing: uiRelativeShortTime(it.CreatedAt),
				Chips: []uiChip{
					{Text: status, Tone: tone},
					{Text: fmt.Sprintf("%d / %d 条消息", it.MessageCount, it.MaxMessages), Tone: uiChipNeutral},
				},
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

type chatPage struct {
	app  *mainApp
	root *walk.Composite

	statsLabel *walk.Label
	moreBtn    *walk.PushButton
	table      *uiList
	model      conversationModel
	splitter   *walk.Splitter

	detailTitle   *walk.Label
	detailMeta    *walk.Label
	messagesView  *uiChatView
	inputEdit     *walk.TextEdit
	chooseBtn     *walk.PushButton
	pasteImageBtn *walk.PushButton
	clearImageBtn *walk.PushButton
	imageLabel    *walk.Label
	sendBtn       *walk.PushButton
	openImagesBtn *walk.PushButton
	blockBtn      *walk.PushButton
	deleteBtn     *walk.PushButton

	items             []clientConversationListItem
	total             int64
	nextCursor        string
	hasMore           bool
	loaded            bool
	currentToken      string
	detail            *clientConversationDetail
	chatImageURLs     []string
	chatImagePath     string
	chatLimit         int
	chatImageTemp     string
	chatDraftTimer    *time.Timer
	chatDraftGen      int
	suppressChatDraft bool

	listSeq          int
	detailSeq        int
	listCancel       context.CancelFunc
	detailCancel     context.CancelFunc
	listLoading      bool
	detailLoading    bool
	listCursor       string
	suppressSelect   bool
	pendingOpenToken string
}

func (c *chatPage) page() declarative.Composite {
	if c.table == nil {
		c.table = newUIList(78, "还没有私聊会话")
		c.model.list = c.table
	}
	if c.messagesView == nil {
		c.messagesView = newUIChatView(defaultImageCache, func(fn func()) {
			c.app.runOnUI(fn)
		}, func(urls []string, idx int) {
			showUIImageViewer(c.app.win, c.app, defaultImageCache, urls, idx)
		})
	}
	listWidget := c.table.widget()
	listWidget.MinSize = declarative.Size{Width: 360, Height: 320}
	return declarative.Composite{
		AssignTo:   &c.root,
		Visible:    false,
		Background: uiThemeBgBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 24, Top: 8, Right: 24, Bottom: 14},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				MaxSize: declarative.Size{Height: 28},
				Layout:  declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{AssignTo: &c.statsLabel, Text: "尚未加载私聊会话", Font: uiSmallFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &c.moreBtn, Text: "加载更多", MinSize: declarative.Size{Height: 28}},
				},
			},
			declarative.HSplitter{
				AssignTo: &c.splitter,
				Children: []declarative.Widget{
					listWidget,
					declarative.Composite{
						MinSize:    declarative.Size{Width: 450, Height: 320},
						Background: uiThemeSurfaceBrush(),
						Layout: declarative.VBox{
							Alignment: declarative.AlignHNearVNear,
							Margins:   declarative.Margins{Left: 18, Top: 12, Right: 16, Bottom: 12},
							Spacing:   5,
						},
						Children: []declarative.Widget{
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Label{AssignTo: &c.detailTitle, Text: "私聊会话", Font: uiTitleFont},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &c.openImagesBtn, Text: "在浏览器打开", MinSize: declarative.Size{Height: 28}},
									declarative.PushButton{AssignTo: &c.blockBtn, Text: "拉黑", MinSize: declarative.Size{Height: 28}},
									declarative.PushButton{AssignTo: &c.deleteBtn, Text: "删除", MinSize: declarative.Size{Height: 28}},
								},
							},
							declarative.Label{AssignTo: &c.detailMeta, Text: "请选择左侧会话", Font: uiSmallFont},
							c.messagesView.widget(),
							declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
								Children: []declarative.Widget{
									declarative.Label{Text: "发送消息", Font: uiSectionFont},
									declarative.Label{Text: "支持文本与单张图片", Font: uiSmallFont},
									declarative.HSpacer{},
								},
							},
							declarative.TextEdit{
								AssignTo:   &c.inputEdit,
								VScroll:    true,
								HScroll:    false,
								Background: uiThemeSurfaceBrush(),
								TextColor:  uiColText,
								MinSize:    declarative.Size{Height: 68},
								MaxSize:    declarative.Size{Height: 68},
							},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.PushButton{AssignTo: &c.chooseBtn, Text: "添加图片…", MinSize: declarative.Size{Height: 30}},
									declarative.PushButton{AssignTo: &c.pasteImageBtn, Text: "粘贴图片", MinSize: declarative.Size{Height: 30}},
									declarative.PushButton{AssignTo: &c.clearImageBtn, Text: "清除", MinSize: declarative.Size{Height: 30}},
									declarative.Label{AssignTo: &c.imageLabel, Text: "未选择图片", Font: uiSmallFont, StretchFactor: 1},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &c.sendBtn, Text: "发送消息 (Ctrl+Enter)", MinSize: declarative.Size{Width: 174, Height: 34}},
								},
							},
							declarative.VSpacer{},
						},
					},
				},
			},
		},
	}
}

func (c *chatPage) bind() {
	c.table.CurrentIndexChanged().Attach(c.onSelectRow)
	c.moreBtn.Clicked().Attach(c.loadMore)
	c.chooseBtn.Clicked().Attach(c.chooseImage)
	c.pasteImageBtn.Clicked().Attach(c.pasteClipboardImage)
	c.clearImageBtn.Clicked().Attach(c.clearImage)
	c.sendBtn.Clicked().Attach(c.sendMessage)
	c.inputEdit.TextChanged().Attach(c.scheduleChatDraftSave)
	attachSubmitShortcut(c.inputEdit, c.sendMessage)
	c.openImagesBtn.Clicked().Attach(c.openImages)
	c.blockBtn.Clicked().Attach(c.toggleBlock)
	c.deleteBtn.Clicked().Attach(c.deleteConversation)
	uiStyleButton(c.moreBtn, uiButtonGhost)
	uiStyleButton(c.sendBtn, uiButtonInk)
	uiStyleButton(c.pasteImageBtn, uiButtonOutline)
	uiStyleButton(c.deleteBtn, uiButtonDanger)
	uiColorLabel(c.statsLabel, uiColMuted)
	uiColorLabel(c.detailTitle, uiColText)
	uiColorLabel(c.detailMeta, uiColMuted)
	uiColorLabel(c.imageLabel, uiColMuted)
	c.moreBtn.SetEnabled(false)
	c.clearDetail("请选择左侧会话")
}

func (c *chatPage) applyLimits(p *clientProfile) {
	if p == nil || c.inputEdit == nil {
		return
	}
	c.chatLimit = p.Limits.ChatMessageLen
	if c.chatLimit > 0 {
		c.inputEdit.SetMaxLength(c.chatLimit)
	}
}

func (c *chatPage) setChatInputSilently(text string) {
	if c.inputEdit == nil {
		return
	}
	c.suppressChatDraft = true
	_ = c.inputEdit.SetText(text)
	c.suppressChatDraft = false
}

func (c *chatPage) scheduleChatDraftSave() {
	if c.suppressChatDraft || c.app == nil || c.app.drafts == nil || c.currentToken == "" || c.inputEdit == nil {
		return
	}
	token := c.currentToken
	text := c.inputEdit.Text()
	c.chatDraftGen++
	gen := c.chatDraftGen
	if c.chatDraftTimer != nil {
		c.chatDraftTimer.Stop()
	}
	c.chatDraftTimer = time.AfterFunc(500*time.Millisecond, func() {
		c.app.runOnUI(func() {
			if c.app.closed.Load() || gen != c.chatDraftGen {
				return
			}
			_ = c.app.drafts.SetChat(token, text)
		})
	})
}

func (c *chatPage) flushChatDraft() {
	c.chatDraftGen++
	if c.chatDraftTimer != nil {
		c.chatDraftTimer.Stop()
		c.chatDraftTimer = nil
	}
	if c.app == nil || c.app.drafts == nil || c.currentToken == "" || c.inputEdit == nil {
		return
	}
	_ = c.app.drafts.SetChat(c.currentToken, c.inputEdit.Text())
}

func (c *chatPage) clearChatDraft(token string) {
	c.chatDraftGen++
	if c.chatDraftTimer != nil {
		c.chatDraftTimer.Stop()
		c.chatDraftTimer = nil
	}
	if c.app != nil && c.app.drafts != nil {
		_ = c.app.drafts.ClearChat(token)
	}
}

func (c *chatPage) chatDraftText(token string) string {
	if c.app == nil || c.app.drafts == nil || token == "" {
		return ""
	}
	return c.app.drafts.Chat(token)
}

func (c *chatPage) ensureLoaded() {
	if !c.loaded && !c.listLoading {
		c.loadFirstPage()
	}
}

func (c *chatPage) loadFirstPage() {
	if c.app == nil || c.app.closed.Load() {
		return
	}
	if c.listLoading && c.listCursor == "" {
		return
	}
	if c.listCancel != nil {
		c.listCancel()
	}
	c.listSeq++
	seq := c.listSeq
	c.listLoading = true
	c.listCursor = ""
	c.app.setStatus("正在加载私聊会话…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	c.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := c.app.api.ListChats(ctx, "", 50)
		c.app.runOnUI(func() {
			if c.app.closed.Load() || seq != c.listSeq {
				return
			}
			c.listLoading = false
			c.listCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				_ = c.statsLabel.SetText("加载私聊失败：" + err.Error())
				c.app.setStatus("加载私聊失败：" + err.Error())
				return
			}
			c.items = append([]clientConversationListItem(nil), resp.Items...)
			c.total = resp.Total
			c.nextCursor = resp.NextCursor
			c.hasMore = resp.HasMore
			c.loaded = true
			c.model.setRows(c.items)
			c.moreBtn.SetEnabled(c.hasMore && c.nextCursor != "")
			_ = c.statsLabel.SetText(fmt.Sprintf("共 %d 个会话", c.total))
			c.app.setStatus(fmt.Sprintf("已加载 %d 个私聊会话", len(c.items)))
			if pending := c.pendingOpenToken; pending != "" {
				c.pendingOpenToken = ""
				c.openConversationNow(pending)
				return
			}
			if c.currentToken != "" && c.selectToken(c.currentToken) {
				return
			}
			if len(c.items) > 0 {
				token := c.items[0].Token
				c.selectToken(token)
				c.loadDetail(token)
				return
			}
			c.clearDetail("暂无会话")
		})
	}()
}

func (c *chatPage) loadMore() {
	if c.app == nil || c.app.closed.Load() || !c.hasMore || c.nextCursor == "" || c.listLoading {
		return
	}
	if c.listCancel != nil {
		c.listCancel()
	}
	c.listSeq++
	seq := c.listSeq
	cursor := c.nextCursor
	c.listLoading = true
	c.listCursor = cursor
	c.moreBtn.SetEnabled(false)
	c.app.setStatus("正在加载更多会话…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	c.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := c.app.api.ListChats(ctx, cursor, 50)
		c.app.runOnUI(func() {
			if c.app.closed.Load() || seq != c.listSeq {
				return
			}
			c.listLoading = false
			c.listCancel = nil
			if err != nil {
				c.moreBtn.SetEnabled(true)
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "加载更多会话失败："+err.Error())
				c.app.setStatus("加载更多会话失败")
				return
			}
			c.items = append(c.items, resp.Items...)
			c.nextCursor = resp.NextCursor
			c.hasMore = resp.HasMore
			c.model.setRows(c.items)
			c.moreBtn.SetEnabled(c.hasMore && c.nextCursor != "")
			if c.currentToken != "" {
				c.selectToken(c.currentToken)
			}
			c.app.setStatus(fmt.Sprintf("已加载 %d 个会话", len(c.items)))
		})
	}()
}

// selectToken 选中列表中对应会话并返回是否找到。
func (c *chatPage) selectToken(token string) bool {
	for i, it := range c.items {
		if it.Token == token {
			c.suppressSelect = true
			_ = c.table.SetCurrentIndex(i)
			c.table.EnsureItemVisible(i)
			c.suppressSelect = false
			return true
		}
	}
	return false
}

func (c *chatPage) openConversation(token string) {
	if token == "" {
		return
	}
	if c.loaded {
		for _, it := range c.items {
			if it.Token == token {
				c.pendingOpenToken = ""
				c.openConversationNow(token)
				return
			}
		}
	}
	c.pendingOpenToken = token
	c.loadFirstPage()
}

func (c *chatPage) openConversationNow(token string) {
	c.selectToken(token)
	c.loadDetail(token)
}

func (c *chatPage) onSelectRow() {
	if c.suppressSelect {
		return
	}
	idx := c.table.CurrentIndex()
	if idx < 0 || idx >= len(c.items) {
		return
	}
	token := c.items[idx].Token
	if token == c.currentToken && c.detail != nil {
		return
	}
	c.loadDetail(token)
}

func (c *chatPage) loadDetail(token string) {
	if c.app == nil || c.app.closed.Load() || token == "" {
		return
	}
	if c.detailLoading && c.currentToken == token {
		return
	}
	c.flushChatDraft()
	if c.detailCancel != nil {
		c.detailCancel()
	}
	c.detailSeq++
	seq := c.detailSeq
	c.detailLoading = true
	c.currentToken = token
	c.setChatInputSilently("")
	_ = c.detailTitle.SetText("私聊会话")
	_ = c.detailMeta.SetText("正在加载消息…")
	c.messagesView.SetMessages(nil)
	c.sendBtn.SetEnabled(false)
	c.app.setStatus("正在加载私聊消息…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	c.detailCancel = cancel
	go func() {
		defer cancel()
		d, err := c.app.api.GetChat(ctx, token)
		c.app.runOnUI(func() {
			if c.app.closed.Load() || seq != c.detailSeq {
				return
			}
			c.detailLoading = false
			c.detailCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				_ = c.detailMeta.SetText("加载会话失败：" + err.Error())
				c.app.setStatus("加载会话失败：" + err.Error())
				return
			}
			c.applyDetail(d)
			c.app.setStatus("私聊会话已加载")
		})
	}()
}

func shortToken(token string) string {
	rs := []rune(token)
	if len(rs) <= 12 {
		return token
	}
	return string(rs[:12]) + "…"
}

func formatChatTranscript(messages []clientChatMessage) string {
	if len(messages) == 0 {
		return "（暂无消息）"
	}
	var b strings.Builder
	for i, m := range messages {
		if i > 0 {
			b.WriteString("\r\n\r\n")
		}
		who := "对方"
		if m.Mine {
			who = "我"
		}
		fmt.Fprintf(&b, "[%s] %s", who, m.CreatedAt.Local().Format("2006-01-02 15:04"))
		b.WriteString("\r\n")
		if m.Blocked {
			b.WriteString("（对方消息已被拉黑隐藏）")
			continue
		}
		hasText := strings.TrimSpace(m.Content) != ""
		if hasText {
			b.WriteString(m.Content)
		}
		if len(m.Images) > 0 {
			if hasText {
				b.WriteString("\r\n")
			}
			for j, img := range m.Images {
				if j > 0 {
					b.WriteString("\r\n")
				}
				b.WriteString("[图片] ")
				b.WriteString(img)
			}
		} else if !hasText {
			b.WriteString("（无内容）")
		}
	}
	return b.String()
}

func (c *chatPage) applyDetail(d *clientConversationDetail) {
	if d == nil {
		return
	}
	if d.Token == "" {
		d.Token = c.currentToken
	}
	if d.Messages == nil {
		d.Messages = []clientChatMessage{}
	}
	c.detail = d
	c.currentToken = d.Token
	c.renderDetail()
	c.setChatInputSilently(c.chatDraftText(d.Token))
	c.clearImage()
}

func (c *chatPage) renderDetail() {
	d := c.detail
	if d == nil {
		return
	}
	_ = c.detailTitle.SetText("私聊会话")
	meta := fmt.Sprintf("会话 %s  ·  消息 %d/%d", shortToken(d.Token), d.MessageCount, d.MaxMessages)
	if d.IsClosed {
		meta += " · 已关闭"
	}
	if d.IsBlocked {
		meta += " · 已拉黑"
	}
	if !d.ChatEnabled {
		meta += " · 私聊功能未开启"
	}
	_ = c.detailMeta.SetText(meta)
	c.messagesView.SetMessages(d.Messages)
	urls := make([]string, 0)
	urls = append(urls, c.messagesView.imageOrder...)
	c.chatImageURLs = urls
	c.openImagesBtn.SetEnabled(len(urls) > 0)
	if d.IsBlocked {
		_ = c.blockBtn.SetText("取消拉黑")
	} else {
		_ = c.blockBtn.SetText("拉黑")
	}
	c.blockBtn.SetEnabled(true)
	c.deleteBtn.SetEnabled(true)
	c.refreshSendEnabled()
}

// applySentMessage 用发送接口返回的消息与会话摘要就地更新当前会话，避免发送后再整段拉取一次详情。
func (c *chatPage) applySentMessage(token string, msg *clientChatMessage, conv *clientConversationRef) {
	d := c.detail
	if d == nil || c.currentToken != token || msg == nil {
		return
	}
	if conv != nil {
		d.MessageCount = conv.MessageCount
		d.MaxMessages = conv.MaxMessages
		d.IsClosed = conv.IsClosed
		d.CanSend = conv.CanSend
	}
	duplicate := false
	if msg.ID != 0 {
		for _, m := range d.Messages {
			if m.ID == msg.ID {
				duplicate = true
				break
			}
		}
	}
	if !duplicate {
		d.Messages = append(d.Messages, *msg)
	}
	c.renderDetail()
}

func (c *chatPage) refreshSendEnabled() {
	if c.detail == nil || c.detail.Token != c.currentToken {
		c.sendBtn.SetEnabled(false)
		c.inputEdit.SetEnabled(false)
		c.chooseBtn.SetEnabled(false)
		c.pasteImageBtn.SetEnabled(false)
		c.clearImageBtn.SetEnabled(false)
		return
	}
	ok := c.detail.CanSend && c.detail.ChatEnabled && !c.detail.IsClosed
	c.sendBtn.SetEnabled(ok)
	c.inputEdit.SetEnabled(ok)
	c.chooseBtn.SetEnabled(ok)
	c.pasteImageBtn.SetEnabled(ok)
	c.clearImageBtn.SetEnabled(ok)
}

func (c *chatPage) clearDetail(msg string) {
	c.flushChatDraft()
	if c.detailCancel != nil {
		c.detailCancel()
		c.detailCancel = nil
	}
	c.detailSeq++
	c.detailLoading = false
	c.detail = nil
	c.currentToken = ""
	if c.detailTitle != nil {
		_ = c.detailTitle.SetText("私聊会话")
	}
	_ = c.detailMeta.SetText(msg)
	c.messagesView.SetMessages(nil)
	c.chatImageURLs = nil
	c.sendBtn.SetEnabled(false)
	c.inputEdit.SetEnabled(false)
	c.chooseBtn.SetEnabled(false)
	c.pasteImageBtn.SetEnabled(false)
	c.clearImageBtn.SetEnabled(false)
	c.openImagesBtn.SetEnabled(false)
	c.blockBtn.SetEnabled(false)
	c.deleteBtn.SetEnabled(false)
	_ = c.blockBtn.SetText("拉黑")
	c.setChatInputSilently("")
	c.clearImage()
}

func (c *chatPage) clearImage() {
	if c.chatImageTemp != "" {
		_ = os.Remove(c.chatImageTemp)
		c.chatImageTemp = ""
	}
	c.chatImagePath = ""
	if c.imageLabel != nil {
		_ = c.imageLabel.SetText("未选择图片")
	}
}

func (c *chatPage) chooseImage() {
	dlg := new(walk.FileDialog)
	dlg.Title = "选择私聊图片"
	dlg.Filter = "图片 (*.png;*.jpg;*.jpeg;*.webp;*.gif)|*.png;*.jpg;*.jpeg;*.webp;*.gif|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	ok, err := dlg.ShowOpen(c.app.win)
	if err != nil {
		showMessageBox(appTitle, "选择图片失败："+err.Error())
		return
	}
	if !ok {
		return
	}
	c.setChatImage(dlg.FilePath, false)
}

func (c *chatPage) setChatImage(path string, fromClipboard bool) {
	if err := validateUploadImageFile(path); err != nil {
		if fromClipboard {
			_ = os.Remove(path)
		}
		showMessageBox(appTitle, err.Error())
		return
	}
	c.clearImage()
	c.chatImagePath = path
	if fromClipboard {
		c.chatImageTemp = path
		_ = c.imageLabel.SetText("剪贴板图片")
	} else {
		_ = c.imageLabel.SetText(filepath.Base(path))
	}
}

func (c *chatPage) pasteClipboardImage() {
	path, err := clipboardImageTempFile()
	if err != nil {
		showMessageBox(appTitle, "读取剪贴板图片失败："+err.Error())
		return
	}
	c.setChatImage(path, true)
}

func (c *chatPage) openImages() {
	if len(c.chatImageURLs) == 0 {
		showMessageBox(appTitle, "当前会话没有图片。")
		return
	}
	openURLs(c.chatImageURLs)
}

func (c *chatPage) updateItemFromSend(token string, conv *clientConversationRef) {
	if conv == nil {
		return
	}
	for i := range c.items {
		if c.items[i].Token != token {
			continue
		}
		c.items[i].MessageCount = conv.MessageCount
		c.items[i].MaxMessages = conv.MaxMessages
		c.items[i].IsClosed = conv.IsClosed
		c.model.setRows(c.items)
		c.selectToken(token)
		return
	}
}

func (c *chatPage) sendMessage() {
	if c.detail == nil || c.currentToken == "" {
		showMessageBox(appTitle, "请先选择一个会话。")
		return
	}
	if c.sendBtn != nil && !c.sendBtn.Enabled() {
		return
	}
	content := strings.TrimSpace(c.inputEdit.Text())
	imagePath := c.chatImagePath
	if content == "" && imagePath == "" {
		showMessageBox(appTitle, "请输入消息内容或选择图片。")
		return
	}
	if c.chatLimit > 0 && utf8.RuneCountInString(content) > c.chatLimit {
		showMessageBox(appTitle, fmt.Sprintf("消息最多 %d 个字符。", c.chatLimit))
		return
	}
	token := c.currentToken
	c.sendBtn.SetEnabled(false)
	c.app.setStatus("正在发送私聊消息…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		sent, conv, err := c.app.api.SendChatMessage(ctx, token, content, imagePath)
		c.app.runOnUI(func() {
			if c.app.closed.Load() {
				return
			}
			if err != nil {
				c.refreshSendEnabled()
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "发送消息失败："+err.Error())
				c.app.setStatus("发送消息失败")
				return
			}
			if c.currentToken == token {
				c.clearChatDraft(token)
				c.setChatInputSilently("")
				c.clearImage()
				c.applySentMessage(token, sent, conv)
			}
			c.updateItemFromSend(token, conv)
			c.app.setStatus("消息已发送")
		})
	}()
}

func (c *chatPage) toggleBlock() {
	if c.detail == nil || c.currentToken == "" {
		showMessageBox(appTitle, "请先选择一个会话。")
		return
	}
	token := c.currentToken
	blocked := c.detail.IsBlocked
	if !blocked && !confirmMessageBox(appTitle, "拉黑后，对方发来的消息将被隐藏。确定拉黑该提问者吗？") {
		return
	}
	c.blockBtn.SetEnabled(false)
	c.app.setStatus("正在更新拉黑状态…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		isBlocked, err := c.app.api.ToggleChatBlock(ctx, token)
		c.app.runOnUI(func() {
			if c.app.closed.Load() {
				return
			}
			c.blockBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "更新拉黑状态失败："+err.Error())
				c.app.setStatus("更新拉黑状态失败")
				return
			}
			for i := range c.items {
				if c.items[i].Token == token {
					c.items[i].IsBlocked = isBlocked
					c.model.setRows(c.items)
					c.selectToken(token)
					break
				}
			}
			if c.currentToken == token {
				c.loadDetail(token)
			}
			if isBlocked {
				c.app.setStatus("已拉黑该提问者")
			} else {
				c.app.setStatus("已取消拉黑")
			}
		})
	}()
}

func (c *chatPage) deleteConversation() {
	if c.detail == nil || c.currentToken == "" {
		showMessageBox(appTitle, "请先选择一个会话。")
		return
	}
	if !confirmMessageBox(appTitle, "确定要删除这个私聊会话吗？此操作不可恢复。") {
		return
	}
	token := c.currentToken
	c.deleteBtn.SetEnabled(false)
	c.app.setStatus("正在删除会话…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := c.app.api.DeleteChat(ctx, token)
		c.app.runOnUI(func() {
			if c.app.closed.Load() {
				return
			}
			if err != nil {
				c.deleteBtn.SetEnabled(true)
				if errors.Is(err, errClientKeyInvalid) {
					c.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "删除会话失败："+err.Error())
				c.app.setStatus("删除会话失败")
				return
			}
			kept := c.items[:0]
			for _, it := range c.items {
				if it.Token != token {
					kept = append(kept, it)
				}
			}
			c.items = kept
			c.model.setRows(c.items)
			if c.total > 0 {
				c.total--
			}
			_ = c.statsLabel.SetText(fmt.Sprintf("共 %d 个会话", c.total))
			if c.currentToken == token {
				c.clearDetail("请选择左侧会话")
				// clearDetail 会先把输入框里尚未发送的文字保存下来，所以删除成功
				// 之后要再把该会话的草稿明确清掉，避免为已删除会话留垃圾。
				c.clearChatDraft(token)
			}
			c.app.setStatus("私聊会话已删除")
		})
	}()
}
