//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
)

type voteListModel struct {
	walk.TableModelBase
	rows []clientVoteSummary
	list *uiList
}

func (m *voteListModel) RowCount() int { return len(m.rows) }

func (m *voteListModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	v := m.rows[row]
	switch col {
	case 0:
		return fmt.Sprintf("#%d", v.ID)
	case 1:
		return oneLine(v.Title)
	case 2:
		return voteTypeText(v.Type)
	case 3:
		return voteStatusText(v.EffectiveStatus)
	case 4:
		return fmt.Sprintf("%d", v.SubmissionCount)
	case 5:
		return fmt.Sprintf("%d", v.OptionCount)
	case 6:
		if v.StartAt != nil {
			return v.StartAt.Local().Format("01-02 15:04")
		}
		return "—"
	}
	return ""
}

func (m *voteListModel) setRows(rows []clientVoteSummary) {
	m.rows = append([]clientVoteSummary(nil), rows...)
	if m.list != nil {
		items := make([]uiListItem, 0, len(m.rows))
		for _, v := range m.rows {
			tone := uiChipNeutral
			switch v.EffectiveStatus {
			case "published":
				tone = uiChipSuccess
			case "not_started":
				tone = uiChipWarn
			case "draft":
				tone = uiChipNeutral
			case "archived":
				tone = uiChipInk
			}
			trailing := "未设开始"
			if v.StartAt != nil {
				trailing = uiRelativeShortTime(*v.StartAt)
			}
			items = append(items, uiListItem{
				Kicker:   fmt.Sprintf("#%d", v.ID),
				Title:    oneLine(v.Title),
				Trailing: trailing,
				Chips: []uiChip{
					{Text: voteTypeText(v.Type), Tone: uiChipNeutral},
					{Text: voteStatusText(v.EffectiveStatus), Tone: tone},
					{Text: fmt.Sprintf("参与 %d", v.SubmissionCount), Tone: uiChipNeutral},
					{Text: fmt.Sprintf("选项 %d", v.OptionCount), Tone: uiChipNeutral},
				},
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

func voteTypeText(t string) string {
	switch t {
	case "single":
		return "单选"
	case "multiple":
		return "多选"
	case "rating":
		return "评分"
	case "rank":
		return "排序"
	case "form":
		return "表单"
	default:
		return t
	}
}

func voteStatusText(s string) string {
	switch s {
	case "draft":
		return "草稿"
	case "published":
		return "进行中"
	case "not_started":
		return "未开始"
	case "ended":
		return "已结束"
	case "archived":
		return "已归档"
	default:
		if s == "" {
			return "—"
		}
		return s
	}
}

type votesPage struct {
	app  *mainApp
	root *walk.Composite

	statusCombo *walk.ComboBox
	newBtn      *walk.PushButton
	moreBtn     *walk.PushButton
	statsLabel  *walk.Label
	table       *uiList
	model       voteListModel

	detailTitle *walk.Label
	detailMeta  *walk.Label
	titleView   *walk.TextEdit
	descView    *walk.TextEdit
	optionsView *walk.TextEdit
	shareLabel  *walk.Label
	editBtn     *walk.PushButton
	publishBtn  *walk.PushButton
	closeBtn    *walk.PushButton
	deleteBtn   *walk.PushButton
	resultsBtn  *walk.PushButton
	exportBtn   *walk.PushButton
	resultsView *walk.TextEdit

	items         []clientVoteSummary
	detail        *clientVoteDetail
	nextCursor    string
	hasMore       bool
	loaded        bool
	currentID     uint
	listSeq       int
	detailSeq     int
	listCancel    context.CancelFunc
	detailCancel  context.CancelFunc
	listLoading   bool
	detailLoading bool
	listKey       string
	suppress      bool
}

func (v *votesPage) page() declarative.Composite {
	if v.table == nil {
		v.table = newUIList(78, "还没有投票")
		v.model.list = v.table
	}
	listWidget := v.table.widget()
	listWidget.MinSize = declarative.Size{Width: 360, Height: 320}
	return declarative.Composite{
		AssignTo:   &v.root,
		Visible:    false,
		Background: uiThemeBgBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 24, Top: 8, Right: 24, Bottom: 14},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				MaxSize: declarative.Size{Height: 34},
				Layout:  declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.ComboBox{AssignTo: &v.statusCombo, Model: []string{"全部投票", "草稿", "进行中", "已结束", "已归档"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 122, Height: 30}},
					declarative.Label{AssignTo: &v.statsLabel, Text: "尚未加载投票", Font: uiSmallFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &v.moreBtn, Text: "加载更多", MinSize: declarative.Size{Height: 30}},
					declarative.PushButton{AssignTo: &v.newBtn, Text: "新建投票…", MinSize: declarative.Size{Width: 108, Height: 34}},
				},
			},
			declarative.HSplitter{
				Children: []declarative.Widget{
					listWidget,
					declarative.Composite{
						MinSize:    declarative.Size{Width: 450, Height: 320},
						Background: uiThemeSurfaceBrush(),
						Layout: declarative.VBox{
							Alignment: declarative.AlignHNearVNear,
							Margins:   declarative.Margins{Left: 18, Top: 12, Right: 16, Bottom: 10},
							Spacing:   5,
						},
						Children: []declarative.Widget{
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Label{AssignTo: &v.detailTitle, Text: "投票详情", Font: uiTitleFont},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &v.editBtn, Text: "编辑…", MinSize: declarative.Size{Height: 28}},
									declarative.PushButton{AssignTo: &v.publishBtn, Text: "发布", MinSize: declarative.Size{Width: 68, Height: 28}},
								},
							},
							declarative.Label{AssignTo: &v.detailMeta, Text: "请选择左侧投票查看详情", Font: uiSmallFont},
							declarative.TextEdit{AssignTo: &v.titleView, ReadOnly: true, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 34}},
							declarative.Label{Text: "描述", Font: uiSectionFont},
							declarative.TextEdit{AssignTo: &v.descView, ReadOnly: true, VScroll: true, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 58}},
							declarative.Label{Text: "选项 / 表单字段", Font: uiSectionFont},
							declarative.TextEdit{AssignTo: &v.optionsView, ReadOnly: true, VScroll: true, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 68}},
							declarative.Label{AssignTo: &v.shareLabel, Text: "", Font: uiSmallFont},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.PushButton{AssignTo: &v.closeBtn, Text: "结束投票", MinSize: declarative.Size{Height: 28}},
									declarative.PushButton{AssignTo: &v.resultsBtn, Text: "刷新结果", MinSize: declarative.Size{Height: 28}},
									declarative.PushButton{AssignTo: &v.exportBtn, Text: "导出 CSV…", MinSize: declarative.Size{Height: 28}},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &v.deleteBtn, Text: "删除投票", MinSize: declarative.Size{Height: 28}},
								},
							},
							declarative.Label{Text: "结果统计", Font: uiSectionFont},
							declarative.TextEdit{AssignTo: &v.resultsView, ReadOnly: true, VScroll: true, HScroll: false, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 120}, StretchFactor: 1},
						},
					},
				},
			},
		},
	}
}

func (v *votesPage) bind() {
	v.table.CurrentIndexChanged().Attach(v.onSelect)
	v.newBtn.Clicked().Attach(func() { v.showEditor(nil) })
	v.moreBtn.Clicked().Attach(v.loadMore)
	v.statusCombo.CurrentIndexChanged().Attach(v.loadFirstPage)
	v.editBtn.Clicked().Attach(func() {
		if v.detail != nil {
			v.showEditor(v.detail)
		}
	})
	v.publishBtn.Clicked().Attach(v.publishSelected)
	v.closeBtn.Clicked().Attach(v.closeSelected)
	v.deleteBtn.Clicked().Attach(v.deleteSelected)
	v.resultsBtn.Clicked().Attach(v.showResults)
	v.exportBtn.Clicked().Attach(v.exportSelected)
	uiStyleButton(v.newBtn, uiButtonInk)
	uiStyleButton(v.publishBtn, uiButtonInk)
	uiStyleButton(v.moreBtn, uiButtonGhost)
	uiStyleButton(v.deleteBtn, uiButtonDanger)
	uiColorLabel(v.statsLabel, uiColMuted)
	uiColorLabel(v.detailTitle, uiColText)
	uiColorLabel(v.detailMeta, uiColMuted)
	uiColorLabel(v.shareLabel, uiColMuted)
	v.moreBtn.SetEnabled(false)
	v.clearDetail("请选择左侧投票查看详情")
}

func (v *votesPage) ensureLoaded() {
	if !v.loaded && !v.listLoading {
		v.loadFirstPage()
	}
}

func (v *votesPage) statusFilter() string {
	idx := -1
	if v.statusCombo != nil {
		idx = v.statusCombo.CurrentIndex()
	}
	switch idx {
	case 1:
		return "draft"
	case 2:
		return "published"
	case 3:
		return "ended"
	case 4:
		return "archived"
	default:
		return ""
	}
}

func (v *votesPage) loadFirstPage() {
	if v.app == nil || v.app.closed.Load() {
		return
	}
	status := v.statusFilter()
	if v.listLoading && v.listKey == status {
		return
	}
	if v.listCancel != nil {
		v.listCancel()
	}
	v.listSeq++
	seq := v.listSeq
	v.listLoading = true
	v.listKey = status
	v.app.setStatus("正在加载投票列表…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	v.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := v.app.api.ListVotes(ctx, status, "", 50)
		v.app.runOnUI(func() {
			if v.app.closed.Load() || seq != v.listSeq {
				return
			}
			v.listLoading = false
			v.listCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				_ = v.statsLabel.SetText("加载失败：" + err.Error())
				v.app.setStatus("加载投票失败：" + err.Error())
				return
			}
			v.items = append([]clientVoteSummary(nil), resp.Items...)
			v.nextCursor = resp.NextCursor
			v.hasMore = resp.HasMore
			v.loaded = true
			v.model.setRows(v.items)
			v.moreBtn.SetEnabled(v.hasMore && v.nextCursor != "")
			_ = v.statsLabel.SetText(fmt.Sprintf("共 %d 个投票", len(v.items)))
			v.app.setStatus(fmt.Sprintf("已加载 %d 个投票", len(v.items)))
			if v.currentID != 0 {
				if v.selectRow(v.currentID) {
					return
				}
				v.clearDetail("请选择左侧投票查看详情")
			}
		})
	}()
}

func (v *votesPage) loadMore() {
	if v.app == nil || v.app.closed.Load() || !v.hasMore || v.nextCursor == "" || v.listLoading {
		return
	}
	if v.listCancel != nil {
		v.listCancel()
	}
	v.listSeq++
	seq := v.listSeq
	status := v.statusFilter()
	cursor := v.nextCursor
	v.listLoading = true
	v.listKey = status + "|" + cursor
	v.moreBtn.SetEnabled(false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	v.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := v.app.api.ListVotes(ctx, status, cursor, 50)
		v.app.runOnUI(func() {
			if v.app.closed.Load() || seq != v.listSeq {
				return
			}
			v.listLoading = false
			v.listCancel = nil
			if err != nil {
				v.moreBtn.SetEnabled(true)
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "加载更多投票失败："+err.Error())
				return
			}
			v.items = append(v.items, resp.Items...)
			v.nextCursor = resp.NextCursor
			v.hasMore = resp.HasMore
			v.model.setRows(v.items)
			v.moreBtn.SetEnabled(v.hasMore && v.nextCursor != "")
			_ = v.statsLabel.SetText(fmt.Sprintf("共 %d 个投票", len(v.items)))
			if v.currentID != 0 {
				v.selectRow(v.currentID)
			}
		})
	}()
}

func (v *votesPage) selectRow(id uint) bool {
	for i, it := range v.items {
		if it.ID == id {
			v.suppress = true
			_ = v.table.SetCurrentIndex(i)
			v.table.EnsureItemVisible(i)
			v.suppress = false
			return true
		}
	}
	return false
}

func (v *votesPage) onSelect() {
	if v.suppress {
		return
	}
	idx := v.table.CurrentIndex()
	if idx < 0 || idx >= len(v.items) {
		return
	}
	id := v.items[idx].ID
	if id == v.currentID && v.detail != nil {
		return
	}
	v.loadDetail(id)
}

func (v *votesPage) loadDetail(id uint) {
	if v.app == nil || v.app.closed.Load() {
		return
	}
	if v.detailLoading && v.currentID == id {
		return
	}
	if v.detailCancel != nil {
		v.detailCancel()
	}
	v.detailSeq++
	seq := v.detailSeq
	v.detailLoading = true
	v.currentID = id
	if v.detailTitle != nil {
		_ = v.detailTitle.SetText(fmt.Sprintf("投票 #%d", id))
	}
	_ = v.detailMeta.SetText("正在加载详情…")
	_ = v.resultsView.SetText("")
	if v.exportBtn != nil {
		v.exportBtn.SetEnabled(false)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	v.detailCancel = cancel
	go func() {
		defer cancel()
		d, err := v.app.api.GetVote(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() || seq != v.detailSeq {
				return
			}
			v.detailLoading = false
			v.detailCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				_ = v.detailMeta.SetText("加载失败：" + err.Error())
				return
			}
			v.applyDetail(d)
		})
	}()
}

func (v *votesPage) applyDetail(d *clientVoteDetail) {
	if d == nil {
		return
	}
	normalizeVoteDetail(d)
	v.detail = d
	v.currentID = d.Vote.ID
	if v.detailTitle != nil {
		_ = v.detailTitle.SetText(fmt.Sprintf("投票 #%d", d.Vote.ID))
	}
	_ = v.titleView.SetText(d.Vote.Title)
	_ = v.descView.SetText(d.Vote.Description)
	var b strings.Builder
	if len(d.Options) > 0 {
		for _, o := range d.Options {
			fmt.Fprintf(&b, "· %s\r\n", o.Content)
		}
	}
	if len(d.FormFields) > 0 {
		for _, f := range d.FormFields {
			fmt.Fprintf(&b, "[%s] %s", f.FieldType, f.Label)
			if f.Required {
				b.WriteString(" *必填")
			}
			if len(f.Options) > 0 {
				fmt.Fprintf(&b, "：%s", strings.Join(f.Options, " / "))
			}
			b.WriteString("\r\n")
		}
	}
	if b.Len() == 0 {
		b.WriteString("（无选项/字段）")
	}
	_ = v.optionsView.SetText(b.String())
	if d.Vote.ShareURL != "" {
		_ = v.shareLabel.SetText("分享链接：" + d.Vote.ShareURL)
	} else {
		_ = v.shareLabel.SetText("")
	}
	meta := fmt.Sprintf("%s  ·  %s  ·  参与 %d  ·  上限 %d", voteTypeText(d.Vote.Type), voteStatusText(d.Vote.EffectiveStatus), d.Vote.SubmissionCount, d.Vote.QuotaLimit)
	if d.LockedContent {
		meta += " · 已发布（类型/选项锁定）"
	}
	_ = v.detailMeta.SetText(meta)
	v.editBtn.SetEnabled(d.CanEdit)
	v.publishBtn.SetEnabled(d.CanPublish)
	v.closeBtn.SetEnabled(d.CanClose)
	v.deleteBtn.SetEnabled(d.CanDelete)
	v.resultsBtn.SetEnabled(true)
	v.exportBtn.SetEnabled(true)
	_ = v.resultsView.SetText("")
}

func (v *votesPage) clearDetail(msg string) {
	if v.detailCancel != nil {
		v.detailCancel()
		v.detailCancel = nil
	}
	v.detailSeq++
	v.detailLoading = false
	v.detail = nil
	v.currentID = 0
	if v.detailTitle != nil {
		_ = v.detailTitle.SetText("投票详情")
	}
	_ = v.detailMeta.SetText(msg)
	_ = v.titleView.SetText("")
	_ = v.descView.SetText("")
	_ = v.optionsView.SetText("")
	_ = v.shareLabel.SetText("")
	_ = v.resultsView.SetText("")
	for _, btn := range []*walk.PushButton{v.editBtn, v.publishBtn, v.closeBtn, v.deleteBtn, v.resultsBtn, v.exportBtn} {
		if btn != nil {
			btn.SetEnabled(false)
		}
	}
}

func (v *votesPage) publishSelected() {
	if v.detail == nil {
		return
	}
	id := v.detail.Vote.ID
	v.app.setStatus("正在发布投票…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		d, err := v.app.api.PublishVote(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				var draftErr *voteDraftSavedError
				if errors.As(err, &draftErr) {
					v.loadFirstPage()
					v.loadDetail(id)
					showMessageBox(appTitle, "草稿已保存，但发布校验未通过：\n"+draftErr.Error()+"\n\n请修改草稿后重新发布。")
					v.app.setStatus("投票已保存为草稿（发布校验未通过）")
					return
				}
				showMessageBox(appTitle, "发布投票失败："+err.Error())
				v.app.setStatus("发布投票失败")
				return
			}
			v.applyDetail(d)
			v.loadFirstPage()
			v.app.setStatus("投票已发布")
		})
	}()
}

func (v *votesPage) closeSelected() {
	if v.detail == nil {
		return
	}
	id := v.detail.Vote.ID
	if !confirmMessageBox(appTitle, "确定要提前结束这个投票吗？") {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		d, err := v.app.api.CloseVote(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "结束投票失败："+err.Error())
				return
			}
			v.applyDetail(d)
			v.loadFirstPage()
			v.app.setStatus("投票已结束")
		})
	}()
}

func (v *votesPage) deleteSelected() {
	if v.detail == nil {
		return
	}
	id := v.detail.Vote.ID
	if !confirmMessageBox(appTitle, "确定要删除这个投票吗？提交记录与文本回复会一并删除，不可恢复。") {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := v.app.api.DeleteVote(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "删除投票失败："+err.Error())
				return
			}
			v.clearDetail("投票已删除")
			v.loadFirstPage()
			v.app.setStatus("投票已删除")
		})
	}()
}

func (v *votesPage) showResults() {
	if v.detail == nil {
		return
	}
	id := v.detail.Vote.ID
	v.resultsBtn.SetEnabled(false)
	_ = v.resultsView.SetText("正在加载结果…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := v.app.api.VoteResults(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() {
				return
			}
			v.resultsBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				_ = v.resultsView.SetText("加载失败：" + err.Error())
				return
			}
			_ = v.resultsView.SetText(formatVoteResultsText(res))
		})
	}()
}

func (v *votesPage) exportSelected() {
	if v.detail == nil || v.detail.Vote.ID == 0 {
		showMessageBox(appTitle, "请先选择一条投票。")
		return
	}
	id := v.detail.Vote.ID
	dlg := new(walk.FileDialog)
	dlg.Title = "导出投票结果 CSV"
	dlg.Filter = "CSV 文件 (*.csv)|*.csv|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	dlg.FilePath = fmt.Sprintf("vote_%d.csv", id)
	saved, err := dlg.ShowSave(v.app.win)
	if err != nil {
		showMessageBox(appTitle, "选择保存位置失败："+err.Error())
		return
	}
	if !saved {
		return
	}
	path := dlg.FilePath
	v.exportBtn.SetEnabled(false)
	v.app.setStatus("正在导出投票结果 CSV…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		data, err := v.app.api.VoteExportCSV(ctx, id)
		v.app.runOnUI(func() {
			if v.app.closed.Load() {
				return
			}
			v.exportBtn.SetEnabled(v.detail != nil && v.detail.Vote.ID == id)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					v.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "导出投票结果失败："+err.Error())
				v.app.setStatus("导出投票结果失败")
				return
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				showMessageBox(appTitle, "保存导出文件失败："+err.Error())
				v.app.setStatus("保存导出文件失败")
				return
			}
			showMessageBox(appTitle, "已导出投票结果到：\n"+path)
			v.app.setStatus("投票结果已导出")
		})
	}()
}

func voteResultMap(v interface{}) map[string]interface{} {
	m, _ := v.(map[string]interface{})
	return m
}

func voteResultSlice(v interface{}) []interface{} {
	s, _ := v.([]interface{})
	return s
}

func voteResultNumber(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	}
	return 0
}

func voteResultString(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func votePercentBar(pct float64) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int((pct + 5) / 10)
	if filled > 10 {
		filled = 10
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
}

// formatVoteResultsText 把服务端聚合结果转成箱主可读的分段统计文本。
func formatVoteResultsText(res map[string]interface{}) string {
	if res == nil {
		return "（暂无结果）"
	}
	results := voteResultMap(res["results"])
	vote := voteResultMap(res["vote"])
	var b strings.Builder
	title := voteResultString(vote["title"])
	if title != "" {
		b.WriteString(title)
		b.WriteString("\r\n")
	}
	if vote != nil {
		fmt.Fprintf(&b, "类型：%s　状态：%s　参与：%d　收集上限：%d\r\n",
			voteTypeText(voteResultString(vote["type"])),
			voteStatusText(voteResultString(vote["effective_status"])),
			int64(voteResultNumber(vote["submission_count"])),
			int64(voteResultNumber(vote["quota_limit"])),
		)
	}
	if results == nil {
		b.WriteString("\r\n（暂无统计结果）\r\n")
		return b.String()
	}
	fmt.Fprintf(&b, "总参与：%d\r\n", int64(voteResultNumber(res["total"])))
	if rt := voteResultString(results["type"]); rt != "" {
		fmt.Fprintf(&b, "统计类型：%s\r\n", voteTypeText(rt))
	}

	if options := voteResultSlice(results["options"]); len(options) > 0 {
		b.WriteString("\r\n【选项统计】\r\n")
		for _, it := range options {
			m := voteResultMap(it)
			opt := voteResultMap(m["option"])
			name := voteResultString(opt["content"])
			count := int64(voteResultNumber(m["count"]))
			pct := voteResultNumber(m["percent"])
			avgRank := voteResultNumber(m["avg_rank"])
			if avgRank > 0 {
				fmt.Fprintf(&b, "• %s　%d 票（%.1f%%）　平均排名 %.2f\r\n", name, count, pct, avgRank)
			} else {
				fmt.Fprintf(&b, "• %s　%d 票（%.1f%%） %s\r\n", name, count, pct, votePercentBar(pct))
			}
		}
	}

	if ratings := voteResultSlice(results["ratings"]); len(ratings) > 0 {
		fmt.Fprintf(&b, "\r\n【评分统计】平均分 %.2f\r\n", voteResultNumber(results["avg_rating"]))
		for _, it := range ratings {
			m := voteResultMap(it)
			cnt := int64(voteResultNumber(m["count"]))
			if cnt == 0 {
				continue
			}
			fmt.Fprintf(&b, "• %d 分：%d 人\r\n", int(voteResultNumber(m["score"])), cnt)
		}
	}

	if rankings := voteResultSlice(results["rankings"]); len(rankings) > 0 {
		fmt.Fprintf(&b, "\r\n【排名统计】平均排名 %.2f\r\n", voteResultNumber(results["avg_rank"]))
		for _, it := range rankings {
			m := voteResultMap(it)
			opt := voteResultMap(m["option"])
			fmt.Fprintf(&b, "• %s　平均排名 %.2f\r\n", voteResultString(opt["content"]), voteResultNumber(m["avg_rank"]))
		}
	}

	if customs := voteResultSlice(results["custom_stats"]); len(customs) > 0 {
		b.WriteString("\r\n【自定义补充】\r\n")
		for _, it := range customs {
			m := voteResultMap(it)
			fmt.Fprintf(&b, "• %s　%d 次\r\n", voteResultString(m["text"]), int64(voteResultNumber(m["count"])))
		}
	}

	if stats := voteResultSlice(results["form_field_stats"]); len(stats) > 0 {
		fmt.Fprintf(&b, "\r\n【表单字段统计】共 %d 份回复\r\n", int64(voteResultNumber(results["form_count"])))
		for i, it := range stats {
			m := voteResultMap(it)
			field := voteResultMap(m["field"])
			fmt.Fprintf(&b, "%d. %s（%s）\r\n", i+1,
				voteResultString(field["label"]), formFieldTypeText(voteResultString(field["field_type"])))
			if total := int64(voteResultNumber(m["total"])); total > 0 {
				fmt.Fprintf(&b, "   有效回答：%d 份\r\n", total)
			}
			if opts := voteResultSlice(m["option_stats"]); len(opts) > 0 {
				for _, oi := range opts {
					om := voteResultMap(oi)
					oo := voteResultMap(om["option"])
					cnt := int64(voteResultNumber(om["count"]))
					if avg := voteResultNumber(om["avg_rank"]); avg > 0 {
						fmt.Fprintf(&b, "   • %s：%d 次，平均排名 %.2f\r\n", voteResultString(oo["content"]), cnt, avg)
					} else {
						fmt.Fprintf(&b, "   • %s：%d 票（%.1f%%）\r\n", voteResultString(oo["content"]), cnt, voteResultNumber(om["percent"]))
					}
				}
			}
			if customs := voteResultSlice(m["custom_stats"]); len(customs) > 0 {
				for _, ci := range customs {
					cm := voteResultMap(ci)
					fmt.Fprintf(&b, "   • 自定义「%s」：%d 次\r\n", voteResultString(cm["text"]), int64(voteResultNumber(cm["count"])))
				}
			}
			if avg := voteResultNumber(m["avg_rating"]); avg > 0 {
				fmt.Fprintf(&b, "   平均评分：%.2f\r\n", avg)
			}
			if avg := voteResultNumber(m["avg_number"]); avg != 0 {
				fmt.Fprintf(&b, "   平均值：%.2f\r\n", avg)
			}
			if avg := voteResultNumber(m["avg_rank"]); avg > 0 {
				fmt.Fprintf(&b, "   平均排名：%.2f\r\n", avg)
			}
			if tc := int64(voteResultNumber(m["text_count"])); tc > 0 {
				fmt.Fprintf(&b, "   文本回答：%d 条\r\n", tc)
			}
		}
	}

	if replies := voteResultMap(res["text_replies"]); len(replies) > 0 {
		labels := make([]string, 0, len(replies))
		for k := range replies {
			labels = append(labels, k)
		}
		sort.Strings(labels)
		b.WriteString("\r\n【文本回复】\r\n")
		for _, label := range labels {
			items := voteResultSlice(replies[label])
			fmt.Fprintf(&b, "%s（%d 条）\r\n", label, len(items))
			for _, ri := range items {
				rm := voteResultMap(ri)
				ts := ""
				if raw := voteResultString(rm["created_at"]); raw != "" {
					if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
						ts = t.Local().Format("01-02 15:04") + " "
					}
				}
				fmt.Fprintf(&b, "  · %s%s\r\n", ts, voteResultString(rm["text"]))
			}
		}
	}
	return b.String()
}

type voteOptionTableModel struct {
	walk.TableModelBase
	rows []string
}

func (m *voteOptionTableModel) RowCount() int { return len(m.rows) }

func (m *voteOptionTableModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	if col == 0 {
		return row + 1
	}
	return m.rows[row]
}

func (m *voteOptionTableModel) setRows(rows []string) {
	m.rows = append([]string(nil), rows...)
	m.PublishRowsReset()
}

type voteFieldTableModel struct {
	walk.TableModelBase
	rows []clientVoteFieldInput
}

func (m *voteFieldTableModel) RowCount() int { return len(m.rows) }

func (m *voteFieldTableModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	f := m.rows[row]
	switch col {
	case 0:
		return row + 1
	case 1:
		return formFieldTypeText(f.FieldType)
	case 2:
		return oneLine(f.Label)
	case 3:
		if f.Required {
			return "必填"
		}
		return "选填"
	case 4:
		if len(f.Options) == 0 {
			return "—"
		}
		return fmt.Sprintf("%d 项", len(f.Options))
	}
	return ""
}

func (m *voteFieldTableModel) setRows(rows []clientVoteFieldInput) {
	m.rows = append([]clientVoteFieldInput(nil), rows...)
	m.PublishRowsReset()
}

var (
	formFieldTypes      = []string{"text", "textarea", "select", "radio", "checkbox", "number", "rating", "rank"}
	formFieldTypeLabels = []string{"单行文本", "多行文本", "下拉选择", "单选", "多选", "数字", "评分", "排序"}
)

func formFieldTypeText(t string) string {
	for i, v := range formFieldTypes {
		if v == t {
			return formFieldTypeLabels[i]
		}
	}
	return t
}

func formFieldTypeIndex(t string) int {
	for i, v := range formFieldTypes {
		if v == t {
			return i
		}
	}
	return 0
}

func fieldOptionsNeedForType(t string) bool {
	switch t {
	case "select", "radio", "checkbox", "rank":
		return true
	}
	return false
}

func (v *votesPage) showEditor(d *clientVoteDetail) {
	if v.app == nil || v.app.closed.Load() {
		return
	}
	editing := d != nil
	locked := editing && d.LockedContent

	var dlg *walk.Dialog
	var titleEdit *walk.LineEdit
	var descEdit *walk.TextEdit
	var typeCombo, visCombo, scopeCombo, showCombo *walk.ComboBox
	var editorTabs *walk.TabWidget
	var allowCustom *walk.CheckBox
	var maxChoicesEdit, startEdit, endEdit, quotaEdit *walk.LineEdit
	var optionsTable, fieldsTable *walk.TableView
	var optionEdit *walk.LineEdit
	var addOptionBtn, updateOptionBtn, delOptionBtn, upOptionBtn, downOptionBtn *walk.PushButton
	var addFieldBtn, editFieldBtn, delFieldBtn, upFieldBtn, downFieldBtn *walk.PushButton
	var optionsStatus, fieldsStatus *walk.Label
	var saveBtn, publishBtn, cancelBtn *walk.PushButton
	var statusLabel *walk.Label

	typeIdx, visIdx, scopeIdx, showIdx := 0, 0, 0, 0
	title, desc, maxChoices, startAt, endAt, quota := "", "", "1", "", "", "0"
	allow := false
	options := make([]string, 0)
	fields := make([]clientVoteFieldInput, 0)
	if editing {
		title = d.Vote.Title
		desc = d.Vote.Description
		maxChoices = strconv.Itoa(d.Vote.MaxChoices)
		if d.Vote.MaxChoices < 1 {
			maxChoices = "1"
		}
		startAt = formatVoteTimeUI(d.Vote.StartAt)
		endAt = formatVoteTimeUI(d.Vote.EndAt)
		quota = strconv.Itoa(d.Vote.QuotaLimit)
		allow = d.Vote.AllowCustom
		for i, t := range []string{"single", "multiple", "rating", "rank", "form"} {
			if d.Vote.Type == t {
				typeIdx = i
			}
		}
		for i, t := range []string{"public", "link_only"} {
			if d.Vote.Visibility == t {
				visIdx = i
			}
		}
		for i, t := range []string{"anyone", "registered_only"} {
			if d.Vote.VoterScope == t {
				scopeIdx = i
			}
		}
		for i, t := range []string{"after_vote", "after_end", "owner_only"} {
			if d.Vote.ShowResult == t {
				showIdx = i
			}
		}
		for _, o := range d.Options {
			options = append(options, o.Content)
		}
		for _, f := range d.FormFields {
			fields = append(fields, clientVoteFieldInput{
				FieldType:   f.FieldType,
				Label:       f.Label,
				Required:    f.Required,
				MaxLength:   f.MaxLength,
				Options:     append([]string(nil), f.Options...),
				AllowCustom: f.AllowCustom,
			})
		}
	}

	optModel := &voteOptionTableModel{}
	fieldModel := &voteFieldTableModel{}

	err := declarative.Dialog{
		AssignTo: &dlg,
		Title:    map[bool]string{true: "编辑投票", false: "新建投票"}[editing],
		Size:     declarative.Size{Width: 900, Height: 840},
		MinSize:  declarative.Size{Width: 820, Height: 720},
		Font:     uiFont,
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12},
			Spacing:   6,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "标题"},
					declarative.LineEdit{AssignTo: &titleEdit, Text: title, StretchFactor: 1},
					declarative.Label{Text: "类型"},
					declarative.ComboBox{AssignTo: &typeCombo, Model: []string{"单选", "多选", "评分", "排序", "表单问卷（多题）"}, CurrentIndex: typeIdx},
				},
			},
			declarative.Label{Text: "描述"},
			declarative.TextEdit{AssignTo: &descEdit, Text: desc, VScroll: true, MinSize: declarative.Size{Height: 64}},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "可见性"},
					declarative.ComboBox{AssignTo: &visCombo, Model: []string{"公开", "仅链接"}, CurrentIndex: visIdx},
					declarative.Label{Text: "参与范围"},
					declarative.ComboBox{AssignTo: &scopeCombo, Model: []string{"任何人", "仅注册用户"}, CurrentIndex: scopeIdx},
					declarative.Label{Text: "结果"},
					declarative.ComboBox{AssignTo: &showCombo, Model: []string{"投票后", "结束后", "仅箱主"}, CurrentIndex: showIdx},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.CheckBox{AssignTo: &allowCustom, Text: "允许自定义补充选项", Checked: allow},
					declarative.Label{Text: "最多选择"},
					declarative.LineEdit{AssignTo: &maxChoicesEdit, Text: maxChoices, MinSize: declarative.Size{Width: 54}},
					declarative.Label{Text: "收集上限（0=不限）"},
					declarative.LineEdit{AssignTo: &quotaEdit, Text: quota, MinSize: declarative.Size{Width: 70}},
					declarative.Label{Text: "开始时间"},
					declarative.LineEdit{AssignTo: &startEdit, Text: startAt, CueBanner: "YYYY-MM-DDTHH:MM", StretchFactor: 1},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "结束时间"},
					declarative.LineEdit{AssignTo: &endEdit, Text: endAt, CueBanner: "YYYY-MM-DDTHH:MM", StretchFactor: 1},
					declarative.Label{Text: "时间格式：YYYY-MM-DDTHH:MM，留空表示不限"},
				},
			},
			declarative.TabWidget{
				AssignTo:      &editorTabs,
				StretchFactor: 1,
				Pages: []declarative.TabPage{
					{
						Title: "投票选项",
						Layout: declarative.VBox{
							Alignment: declarative.AlignHNearVNear,
							Margins:   declarative.Margins{Left: 8, Top: 8, Right: 8, Bottom: 8},
							Spacing:   5,
						},
						Children: []declarative.Widget{
							declarative.Label{Text: "单选 / 多选 / 排序题使用；评分题不需要选项。选项按顺序展示，可上移/下移调整。"},
							declarative.TableView{
								AssignTo:         &optionsTable,
								Model:            optModel,
								MinSize:          declarative.Size{Height: 130},
								AlternatingRowBG: true,
								Columns: []declarative.TableViewColumn{
									{Title: "#", Width: 40},
									{Title: "选项内容", Width: 600},
								},
							},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Label{Text: "选中或新选项"},
									declarative.LineEdit{AssignTo: &optionEdit, CueBanner: "输入一个选项内容…", StretchFactor: 1},
									declarative.PushButton{AssignTo: &addOptionBtn, Text: "添加"},
									declarative.PushButton{AssignTo: &updateOptionBtn, Text: "更新选中"},
									declarative.PushButton{AssignTo: &delOptionBtn, Text: "删除"},
									declarative.PushButton{AssignTo: &upOptionBtn, Text: "上移"},
									declarative.PushButton{AssignTo: &downOptionBtn, Text: "下移"},
								},
							},
							declarative.Label{AssignTo: &optionsStatus, Text: "尚未添加选项", StretchFactor: 1},
						},
					},
					{
						Title: "表单问题（多题）",
						Layout: declarative.VBox{
							Alignment: declarative.AlignHNearVNear,
							Margins:   declarative.Margins{Left: 8, Top: 8, Right: 8, Bottom: 8},
							Spacing:   5,
						},
						Children: []declarative.Widget{
							declarative.Label{Text: "仅「表单问卷（多题）」类型使用。可添加多道问题，支持文本、选择、评分、数字、排序等题型。"},
							declarative.TableView{
								AssignTo:         &fieldsTable,
								Model:            fieldModel,
								MinSize:          declarative.Size{Height: 160},
								AlternatingRowBG: true,
								Columns: []declarative.TableViewColumn{
									{Title: "#", Width: 40},
									{Title: "题型", Width: 100},
									{Title: "题目", Width: 380},
									{Title: "必填", Width: 60},
									{Title: "选项", Width: 70},
								},
							},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.PushButton{AssignTo: &addFieldBtn, Text: "添加问题…"},
									declarative.PushButton{AssignTo: &editFieldBtn, Text: "编辑选中…"},
									declarative.PushButton{AssignTo: &delFieldBtn, Text: "删除"},
									declarative.PushButton{AssignTo: &upFieldBtn, Text: "上移"},
									declarative.PushButton{AssignTo: &downFieldBtn, Text: "下移"},
									declarative.HSpacer{},
								},
							},
							declarative.Label{AssignTo: &fieldsStatus, Text: "尚未添加表单问题", StretchFactor: 1},
						},
					},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &saveBtn, Text: "保存草稿"},
					declarative.PushButton{AssignTo: &publishBtn, Text: "保存并发布"},
					declarative.HSpacer{},
					declarative.Label{AssignTo: &statusLabel, Text: "", StretchFactor: 1},
					declarative.PushButton{AssignTo: &cancelBtn, Text: "取消"},
				},
			},
		},
	}.Create(v.app.win)
	if err != nil {
		showMessageBox(appTitle, "无法打开投票编辑窗口："+err.Error())
		return
	}
	uiStyleButton(saveBtn, uiButtonInk)
	uiStyleButton(publishBtn, uiButtonOutline)
	uiStyleButton(cancelBtn, uiButtonOutline)
	uiStyleButton(addOptionBtn, uiButtonOutline)
	uiStyleButton(delOptionBtn, uiButtonDanger)
	uiStyleButton(delFieldBtn, uiButtonDanger)
	uiThemeNativeControls(dlg.Handle())
	v.app.registerDialog(dlg)
	defer v.app.unregisterDialog(dlg)

	if locked {
		typeCombo.SetEnabled(false)
		maxChoicesEdit.SetEnabled(false)
		optionEdit.SetEnabled(false)
		for _, b := range []*walk.PushButton{addOptionBtn, updateOptionBtn, delOptionBtn, upOptionBtn, downOptionBtn, addFieldBtn, editFieldBtn, delFieldBtn, upFieldBtn, downFieldBtn} {
			b.SetEnabled(false)
		}
		publishBtn.SetEnabled(false)
		saveBtn.SetText("保存修改")
	}

	refreshOptions := func(selectIdx int) {
		optModel.setRows(options)
		if selectIdx < 0 || selectIdx >= len(options) {
			selectIdx = -1
		}
		if selectIdx >= 0 {
			optionsTable.SetCurrentIndex(selectIdx)
		}
		if len(options) == 0 {
			_ = optionsStatus.SetText("尚未添加选项（单选/多选/排序题发布前至少需要 2 个）")
		} else {
			_ = optionsStatus.SetText(fmt.Sprintf("共 %d 个选项", len(options)))
		}
	}
	refreshFields := func(selectIdx int) {
		fieldModel.setRows(fields)
		if selectIdx < 0 || selectIdx >= len(fields) {
			selectIdx = -1
		}
		if selectIdx >= 0 {
			fieldsTable.SetCurrentIndex(selectIdx)
		}
		if len(fields) == 0 {
			_ = fieldsStatus.SetText("尚未添加表单问题（表单问卷发布前至少需要 1 道）")
		} else {
			_ = fieldsStatus.SetText(fmt.Sprintf("共 %d 道问题", len(fields)))
		}
	}
	refreshOptions(-1)
	refreshFields(-1)
	if typeCombo.CurrentIndex() == 4 {
		editorTabs.SetCurrentIndex(1)
	} else {
		editorTabs.SetCurrentIndex(0)
	}
	typeCombo.CurrentIndexChanged().Attach(func() {
		if locked {
			return
		}
		if typeCombo.CurrentIndex() == 4 {
			editorTabs.SetCurrentIndex(1)
		} else {
			editorTabs.SetCurrentIndex(0)
		}
	})

	optionsTable.CurrentIndexChanged().Attach(func() {
		idx := optionsTable.CurrentIndex()
		if idx >= 0 && idx < len(options) {
			_ = optionEdit.SetText(options[idx])
		}
	})
	addOptionBtn.Clicked().Attach(func() {
		text := strings.TrimSpace(optionEdit.Text())
		if text == "" {
			showMessageBox(appTitle, "请输入选项内容。")
			return
		}
		options = append(options, text)
		_ = optionEdit.SetText("")
		refreshOptions(len(options) - 1)
	})
	updateOptionBtn.Clicked().Attach(func() {
		idx := optionsTable.CurrentIndex()
		if idx < 0 || idx >= len(options) {
			showMessageBox(appTitle, "请先在列表中选中一个选项。")
			return
		}
		text := strings.TrimSpace(optionEdit.Text())
		if text == "" {
			showMessageBox(appTitle, "选项内容不能为空。")
			return
		}
		options[idx] = text
		refreshOptions(idx)
	})
	delOptionBtn.Clicked().Attach(func() {
		idx := optionsTable.CurrentIndex()
		if idx < 0 || idx >= len(options) {
			return
		}
		options = append(options[:idx], options[idx+1:]...)
		_ = optionEdit.SetText("")
		refreshOptions(idx)
	})
	upOptionBtn.Clicked().Attach(func() {
		idx := optionsTable.CurrentIndex()
		if idx <= 0 || idx >= len(options) {
			return
		}
		options[idx-1], options[idx] = options[idx], options[idx-1]
		refreshOptions(idx - 1)
	})
	downOptionBtn.Clicked().Attach(func() {
		idx := optionsTable.CurrentIndex()
		if idx < 0 || idx >= len(options)-1 {
			return
		}
		options[idx+1], options[idx] = options[idx], options[idx+1]
		refreshOptions(idx + 1)
	})

	addFieldBtn.Clicked().Attach(func() {
		f, ok := v.showFieldEditor(dlg, clientVoteFieldInput{FieldType: "text"})
		if !ok {
			return
		}
		fields = append(fields, f)
		refreshFields(len(fields) - 1)
	})
	editFieldBtn.Clicked().Attach(func() {
		idx := fieldsTable.CurrentIndex()
		if idx < 0 || idx >= len(fields) {
			showMessageBox(appTitle, "请先在列表中选中一道问题。")
			return
		}
		f, ok := v.showFieldEditor(dlg, fields[idx])
		if !ok {
			return
		}
		fields[idx] = f
		refreshFields(idx)
	})
	delFieldBtn.Clicked().Attach(func() {
		idx := fieldsTable.CurrentIndex()
		if idx < 0 || idx >= len(fields) {
			return
		}
		fields = append(fields[:idx], fields[idx+1:]...)
		refreshFields(idx)
	})
	upFieldBtn.Clicked().Attach(func() {
		idx := fieldsTable.CurrentIndex()
		if idx <= 0 || idx >= len(fields) {
			return
		}
		fields[idx-1], fields[idx] = fields[idx], fields[idx-1]
		refreshFields(idx - 1)
	})
	downFieldBtn.Clicked().Attach(func() {
		idx := fieldsTable.CurrentIndex()
		if idx < 0 || idx >= len(fields)-1 {
			return
		}
		fields[idx+1], fields[idx] = fields[idx], fields[idx+1]
		refreshFields(idx + 1)
	})

	submit := func(action string) {
		typeVals := []string{"single", "multiple", "rating", "rank", "form"}
		visVals := []string{"public", "link_only"}
		scopeVals := []string{"anyone", "registered_only"}
		showVals := []string{"after_vote", "after_end", "owner_only"}
		tIdx := typeCombo.CurrentIndex()
		if tIdx < 0 || tIdx >= len(typeVals) {
			tIdx = 0
		}
		vIdx := visCombo.CurrentIndex()
		if vIdx < 0 || vIdx >= len(visVals) {
			vIdx = 0
		}
		scIdx := scopeCombo.CurrentIndex()
		if scIdx < 0 || scIdx >= len(scopeVals) {
			scIdx = 0
		}
		shIdx := showCombo.CurrentIndex()
		if shIdx < 0 || shIdx >= len(showVals) {
			shIdx = 0
		}
		if locked {
			action = "update"
		}
		payload := clientVotePayload{
			Title:       stringPtr(strings.TrimSpace(titleEdit.Text())),
			Description: stringPtr(strings.TrimSpace(descEdit.Text())),
			Visibility:  stringPtr(visVals[vIdx]),
			VoterScope:  stringPtr(scopeVals[scIdx]),
			ShowResult:  stringPtr(showVals[shIdx]),
			AllowCustom: boolPtr(allowCustom.Checked()),
			Action:      action,
		}
		if !locked {
			payload.Type = stringPtr(typeVals[tIdx])
			if n, err := strconv.Atoi(strings.TrimSpace(maxChoicesEdit.Text())); err == nil && n > 0 {
				payload.MaxChoices = &n
			}
			if typeVals[tIdx] == "form" {
				cp := make([]clientVoteFieldInput, 0, len(fields))
				for _, f := range fields {
					f.Options = append([]string(nil), f.Options...)
					cp = append(cp, f)
				}
				payload.FormFields = cp
			} else {
				payload.Options = append([]string(nil), options...)
			}
		}
		if n, err := strconv.Atoi(strings.TrimSpace(quotaEdit.Text())); err == nil && n >= 0 {
			payload.QuotaLimit = &n
		}
		payload.StartAt = stringPtr(strings.TrimSpace(startEdit.Text()))
		payload.EndAt = stringPtr(strings.TrimSpace(endEdit.Text()))

		var sendVote func(force bool)
		sendVote = func(force bool) {
			saveBtn.SetEnabled(false)
			publishBtn.SetEnabled(false)
			_ = statusLabel.SetText("正在保存…")
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
				defer cancel()
				var out *clientVoteDetail
				var err error
				if editing {
					out, err = v.app.api.UpdateVote(ctx, d.Vote.ID, payload, force)
				} else {
					out, err = v.app.api.CreateVote(ctx, payload)
				}
				v.app.runOnUI(func() {
					if v.app.closed.Load() {
						return
					}
					if !locked {
						saveBtn.SetEnabled(true)
						publishBtn.SetEnabled(true)
					}
					if err != nil {
						if errors.Is(err, errClientKeyInvalid) {
							dlg.Close(0)
							v.app.handleKeyInvalid()
							return
						}
						if editing && isEditConflict(err) {
							if confirmMessageBox(appTitle, "这条投票已在其他设备更新。\n\n是：用我刚才的编辑内容明确覆盖；\n否：放弃本次编辑并加载最新投票内容。") {
								sendVote(true)
								return
							}
							dlg.Close(0)
							v.loadDetail(d.Vote.ID)
							v.app.setStatus("已加载其他设备的最新投票内容")
							return
						}
						var draftErr *voteDraftSavedError
						if errors.As(err, &draftErr) {
							// 服务端在 400/403 中明确返回 draft_saved:true：草稿已经落库（更新场景沿用原 ID），
							// 关闭编辑框并转为草稿态，避免用户再点“保存并发布”重复创建草稿。
							dlg.Close(0)
							v.loadFirstPage()
							if out != nil && out.Vote.ID != 0 {
								v.loadDetail(out.Vote.ID)
							}
							if action == "publish" {
								v.app.setStatus("投票已保存为草稿（发布校验未通过）")
								showMessageBox(appTitle, "草稿已保存，但发布校验未通过：\n"+draftErr.Error()+"\n\n请关闭后在草稿中找到该投票，修改后重新发布，不要重复新建。")
							} else {
								v.app.setStatus("投票已保存为草稿")
								showMessageBox(appTitle, "草稿已保存，但服务器返回了错误：\n"+draftErr.Error())
							}
							return
						}
						_ = statusLabel.SetText("保存失败")
						showMessageBox(appTitle, "保存投票失败："+err.Error())
						return
					}
					dlg.Close(0)
					if out != nil {
						v.applyDetail(out)
					}
					v.loadFirstPage()
					if action == "publish" && out != nil && out.Vote.Status == "draft" {
						showMessageBox(appTitle, "投票已保存为草稿，但发布校验未通过；请编辑后重试。")
					} else if action == "publish" {
						v.app.setStatus("投票已发布")
					} else if editing {
						v.app.setStatus("投票已更新")
					} else {
						v.app.setStatus("投票已保存为草稿")
					}
				})
			}()
		}
		sendVote(false)
	}
	saveBtn.Clicked().Attach(func() { submit("draft") })
	publishBtn.Clicked().Attach(func() { submit("publish") })
	cancelBtn.Clicked().Attach(func() { dlg.Close(0) })
	dlg.Run()
}

// showFieldEditor 编辑表单问卷中的一道问题（字段），避免让用户手写 JSON。
func (v *votesPage) showFieldEditor(owner walk.Form, initial clientVoteFieldInput) (clientVoteFieldInput, bool) {
	if owner == nil {
		owner = v.app.win
	}
	var dlg *walk.Dialog
	var typeCombo *walk.ComboBox
	var labelEdit, maxLenEdit *walk.LineEdit
	var requiredCheck, allowCustomCheck *walk.CheckBox
	var optionsEdit *walk.TextEdit
	var okBtn, cancelBtn *walk.PushButton
	var result clientVoteFieldInput
	accepted := false

	maxLen := "0"
	if initial.MaxLength > 0 {
		maxLen = strconv.Itoa(initial.MaxLength)
	}
	err := declarative.Dialog{
		AssignTo: &dlg,
		Title:    "表单问题",
		Size:     declarative.Size{Width: 580, Height: 490},
		MinSize:  declarative.Size{Width: 520, Height: 430},
		Font:     uiFont,
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12},
			Spacing:   6,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "题型"},
					declarative.ComboBox{AssignTo: &typeCombo, Model: formFieldTypeLabels, CurrentIndex: formFieldTypeIndex(initial.FieldType)},
					declarative.Label{Text: "题目"},
					declarative.LineEdit{AssignTo: &labelEdit, Text: initial.Label, StretchFactor: 1},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.CheckBox{AssignTo: &requiredCheck, Text: "必填", Checked: initial.Required},
					declarative.Label{Text: "字数上限（0=不限）"},
					declarative.LineEdit{AssignTo: &maxLenEdit, Text: maxLen, MinSize: declarative.Size{Width: 70}},
					declarative.CheckBox{AssignTo: &allowCustomCheck, Text: "允许补充自定义选项", Checked: initial.AllowCustom},
				},
			},
			declarative.Label{Text: "选项（每行一个；选择 / 单选 / 多选 / 排序题使用，排序题至少 2 个）"},
			declarative.TextEdit{AssignTo: &optionsEdit, Text: strings.Join(initial.Options, "\r\n"), VScroll: true, HScroll: true, MinSize: declarative.Size{Height: 170}, StretchFactor: 1},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &okBtn, Text: "确定"},
					declarative.PushButton{AssignTo: &cancelBtn, Text: "取消"},
				},
			},
		},
	}.Create(owner)
	if err != nil {
		showMessageBox(appTitle, "无法打开表单问题编辑窗口："+err.Error())
		return result, false
	}
	uiStyleButton(okBtn, uiButtonInk)
	uiStyleButton(cancelBtn, uiButtonOutline)
	uiThemeNativeControls(dlg.Handle())
	v.app.registerDialog(dlg)
	defer v.app.unregisterDialog(dlg)

	okBtn.Clicked().Attach(func() {
		label := strings.TrimSpace(labelEdit.Text())
		if label == "" {
			showMessageBox(appTitle, "题目不能为空。")
			return
		}
		maxLength := 0
		if raw := strings.TrimSpace(maxLenEdit.Text()); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || n > 2000 {
				showMessageBox(appTitle, "字数上限需为 0 到 2000 之间的整数。")
				return
			}
			maxLength = n
		}
		idx := typeCombo.CurrentIndex()
		if idx < 0 || idx >= len(formFieldTypes) {
			idx = 0
		}
		fieldType := formFieldTypes[idx]
		optLines := make([]string, 0)
		if fieldOptionsNeedForType(fieldType) || strings.TrimSpace(optionsEdit.Text()) != "" {
			for _, line := range strings.Split(strings.ReplaceAll(optionsEdit.Text(), "\r\n", "\n"), "\n") {
				if s := strings.TrimSpace(line); s != "" {
					optLines = append(optLines, s)
				}
			}
		}
		if fieldType == "rank" && len(optLines) == 1 {
			showMessageBox(appTitle, "排序题至少需要 2 个选项（草稿可先留空）。")
			return
		}
		result = clientVoteFieldInput{
			FieldType:   fieldType,
			Label:       label,
			Required:    requiredCheck.Checked(),
			MaxLength:   maxLength,
			Options:     optLines,
			AllowCustom: allowCustomCheck.Checked(),
		}
		accepted = true
		dlg.Close(0)
	})
	cancelBtn.Clicked().Attach(func() { dlg.Close(0) })
	dlg.Run()
	return result, accepted
}

func formatVoteTimeUI(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02T15:04")
}

func stringPtr(s string) *string { return &s }
func boolPtr(v bool) *bool       { return &v }
