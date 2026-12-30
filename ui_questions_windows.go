//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
)

type questionListModel struct {
	walk.TableModelBase
	rows []clientQuestionListItem
	list *uiList
}

func (m *questionListModel) RowCount() int { return len(m.rows) }

func (m *questionListModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	it := m.rows[row]
	switch col {
	case 0:
		return fmt.Sprintf("#%d", it.ID)
	case 1:
		return oneLine(markdownPlainText(it.Content))
	case 2:
		status := "未回答"
		if it.IsAnswered {
			status = "已回答"
		}
		read := "未读"
		if it.IsRead {
			read = "已读"
		}
		return status + " · " + read
	case 3:
		flags := make([]string, 0, 3)
		if it.IsPinned {
			flags = append(flags, "置顶")
		}
		if it.IsPrivate {
			flags = append(flags, "私密")
		}
		if it.ReportCount > 0 {
			flags = append(flags, fmt.Sprintf("举报%d", it.ReportCount))
		}
		if len(flags) == 0 {
			return "—"
		}
		return strings.Join(flags, " ")
	case 4:
		return it.CreatedAt.Local().Format("01-02 15:04")
	}
	return ""
}

func (m *questionListModel) setRows(rows []clientQuestionListItem) {
	m.rows = append([]clientQuestionListItem(nil), rows...)
	if m.list != nil {
		m.list.SetItems(questionUIItems(m.rows))
	}
	m.PublishRowsReset()
}

func questionUIItems(rows []clientQuestionListItem) []uiListItem {
	items := make([]uiListItem, 0, len(rows))
	for _, it := range rows {
		chips := make([]uiChip, 0, 5)
		if it.IsAnswered {
			chips = append(chips, uiChip{"已回答", uiChipSuccess})
		} else {
			chips = append(chips, uiChip{"待回答", uiChipWarn})
		}
		if !it.IsRead {
			chips = append(chips, uiChip{"未读", uiChipAccent})
		}
		if it.IsPinned {
			chips = append(chips, uiChip{"置顶", uiChipNeutral})
		}
		if it.IsPrivate {
			chips = append(chips, uiChip{"私密", uiChipNeutral})
		}
		if it.ReportCount > 0 {
			chips = append(chips, uiChip{fmt.Sprintf("举报 %d", it.ReportCount), uiChipDanger})
		}
		items = append(items, uiListItem{
			Kicker:    fmt.Sprintf("#%d", it.ID),
			Title:     oneLine(markdownPlainText(it.Content)),
			Trailing:  uiRelativeShortTime(it.CreatedAt),
			Chips:     chips,
			Emphasize: !it.IsRead || !it.IsAnswered,
		})
	}
	return items
}

type followUpModel struct {
	walk.TableModelBase
	rows []clientFollowUpItem
	list *uiList
}

func (m *followUpModel) RowCount() int { return len(m.rows) }

func (m *followUpModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	fu := m.rows[row]
	if col == 0 {
		return oneLine(markdownPlainText(fu.Content))
	}
	if strings.TrimSpace(fu.Answer) == "" {
		return "（未回答）"
	}
	return oneLine(markdownPlainText(fu.Answer))
}

func (m *followUpModel) setRows(rows []clientFollowUpItem) {
	m.rows = append([]clientFollowUpItem(nil), rows...)
	if m.list != nil {
		items := make([]uiListItem, 0, len(m.rows))
		for _, fu := range m.rows {
			answer := strings.TrimSpace(fu.Answer)
			if answer == "" {
				answer = "尚未回答"
			} else {
				answer = "答：" + oneLine(markdownPlainText(answer))
			}
			items = append(items, uiListItem{
				Kicker:           "追问",
				Title:            oneLine(markdownPlainText(fu.Content)),
				Subtitle:         answer,
				Trailing:         uiRelativeShortTime(fu.CreatedAt),
				SubtitleIsAnswer: strings.TrimSpace(fu.Answer) != "",
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type questionPage struct {
	app  *mainApp
	root *walk.Composite

	// 顶部筛选与搜索
	statusCombo    *walk.ComboBox
	typeCombo      *walk.ComboBox
	readCombo      *walk.ComboBox
	sortCombo      *walk.ComboBox
	reportedCheck  *walk.CheckBox
	searchEdit     *walk.LineEdit
	searchBtn      *walk.PushButton
	resetFilterBtn *walk.PushButton
	moreBtn        *walk.PushButton
	statsLabel     *walk.Label

	// 列表
	table    *uiList
	model    questionListModel
	splitter *walk.Splitter

	// 页面容器：专注阅读时隐藏筛选行与列表，让详情占满整页。
	searchRow   *walk.Composite
	filterRow   *walk.Composite
	statsRow    *walk.Composite
	detailPanel *walk.Composite
	focusBtn    *walk.PushButton
	focusMode   bool

	// 详情
	detailTitle                                                      *walk.Label
	detailMeta                                                       *walk.Label
	questionTitle                                                    *walk.Label
	answerTitle                                                      *walk.Label
	detailTabs                                                       *uiTabs
	questionCard                                                     *walk.Composite
	answerCard                                                       *walk.Composite
	answerPanel                                                      *walk.Composite
	followUpPanel                                                    *walk.Composite
	managePanel                                                      *walk.Composite
	answerEditTools                                                  *walk.Composite
	followUpComposer                                                 *walk.Composite
	answerHint                                                       *walk.Label
	manageHint                                                       *walk.Label
	contentView                                                      *uiMarkdownView
	answerView                                                       *uiMarkdownView
	followUpPreview                                                  *uiMarkdownView
	askImagesStrip                                                   *uiImageStrip
	answerImagesStrip                                                *uiImageStrip
	askImagesLabel                                                   *walk.Label
	openAskImagesBtn                                                 *walk.PushButton
	copyQuestionBtn                                                  *walk.PushButton
	answerEdit                                                       *walk.TextEdit
	chooseImageBtn                                                   *walk.PushButton
	pasteImageBtn                                                    *walk.PushButton
	clearImageBtn                                                    *walk.PushButton
	answerImageLabel                                                 *walk.Label
	editAnswerBtn                                                    *walk.PushButton
	answerBtn                                                        *walk.PushButton
	cancelAnswerBtn                                                  *walk.PushButton
	answerImagesLabel                                                *walk.Label
	openAnswerImagesBtn                                              *walk.PushButton
	copyAnswerBtn                                                    *walk.PushButton
	followUpsLabel                                                   *walk.Label
	followUpsTable                                                   *uiList
	followUpModel                                                    followUpModel
	followUpAnswerEdit                                               *walk.TextEdit
	followUpAnswerBtn                                                *walk.PushButton
	readBtn, unreadBtn, nextUnreadBtn, pinBtn, privateBtn, deleteBtn *walk.PushButton

	items      []clientQuestionListItem
	stats      *clientQuestionStats
	nextCursor string
	hasMore    bool
	loaded     bool
	currentID  uint
	detail     *clientQuestionDetail

	pendingOpenID      uint
	listSeq            int
	detailSeq          int
	listKey            clientQuestionListFilter
	listCancel         context.CancelFunc
	detailCancel       context.CancelFunc
	listLoading        bool
	detailLoading      bool
	suppressFilterLoad bool

	suppressSelect     bool
	suppressFollowUp   bool
	selectedFollowUpID uint
	answerComposing    bool
	answerImagePath    string
	answerImageTemp    string
	answerDraftTimer   *time.Timer
	answerDraftGen     int
	followUpDraftTimer *time.Timer
	followUpDraftGen   int
	answerLimit        int
	followUpLimit      int
	contentFitH        int
	contentFitMin      int
	answerFitH         int
	answerFitMin       int
}

func (q *questionPage) page() declarative.Composite {
	if q.contentView == nil {
		baseURL := ""
		if q.app != nil && q.app.key != nil {
			baseURL = q.app.key.Server
		}
		q.contentView = newUIMarkdownView(68)
		q.contentView.SetAutoHeight(true)
		q.contentView.onFit = q.onContentViewFit
		q.contentView.SetBaseURL(baseURL)
		q.contentView.SetCardStyle(uiColAccentSoft, 0, 0, 14, 12)
		q.answerView = newUIMarkdownView(76)
		q.answerView.SetAutoHeight(true)
		q.answerView.onFit = q.onAnswerViewFit
		q.answerView.SetBaseURL(baseURL)
		q.answerView.SetCardStyle(uiColSuccessSoft, 0, 0, 14, 12)
		q.followUpPreview = newUIMarkdownView(78)
		q.followUpPreview.SetBaseURL(baseURL)
		syncUI := func(fn func()) {
			if q.app != nil {
				q.app.runOnUI(fn)
			}
		}
		q.askImagesStrip = newUIImageStrip(defaultImageCache, syncUI, func(i int) {
			if q.detail != nil {
				showUIImageViewer(q.app.win, q.app, defaultImageCache, q.detail.AskImages, i)
			}
		})
		q.answerImagesStrip = newUIImageStrip(defaultImageCache, syncUI, func(i int) {
			if q.detail != nil {
				showUIImageViewer(q.app.win, q.app, defaultImageCache, q.detail.AnswerImages, i)
			}
		})
		q.askImagesStrip.background = uiColAccentSoft
		q.askImagesStrip.padLeft, q.askImagesStrip.padRight = 14, 14
		q.answerImagesStrip.background = uiColSuccessSoft
		q.answerImagesStrip.padLeft, q.answerImagesStrip.padRight = 14, 14
	}
	if q.table == nil {
		q.table = newUIList(76, "这个筛选下还没有提问")
		q.model.list = q.table
	}
	if q.followUpsTable == nil {
		q.followUpsTable = newUIList(54, "还没有追问")
		q.followUpModel.list = q.followUpsTable
	}
	if q.detailTabs == nil {
		q.detailTabs = newUITabs([]string{"回答", "追问", "管理"}, 0, q.setDetailTab)
	}
	listWidget := q.table.widget()
	// 默认把约 60% 的宽度留给提问详情，左侧列表只作为索引。
	listWidget.StretchFactor = 40
	listWidget.MinSize = declarative.Size{Width: 360, Height: 320}
	followWidget := q.followUpsTable.widget()
	followWidget.MinSize = declarative.Size{Height: 118}
	followWidget.MaxSize = declarative.Size{Height: 118}
	contentWidget := q.contentView.widget()
	answerWidget := q.answerView.widget()
	answerWidget.Visible = false
	followUpPreviewWidget := q.followUpPreview.widget()
	followUpPreviewWidget.Visible = false
	askStripWidget := q.askImagesStrip.widget()
	askStripWidget.Visible = false
	answerStripWidget := q.answerImagesStrip.widget()
	answerStripWidget.Visible = false
	questionCardWidget := declarative.Composite{
		AssignTo:   &q.questionCard,
		Visible:    false,
		Background: declarative.SolidColorBrush{Color: uiColAccentSoft},
		Layout: declarative.VBox{
			Alignment:   declarative.AlignHNearVNear,
			MarginsZero: true,
			SpacingZero: true,
		},
		Children: []declarative.Widget{contentWidget, askStripWidget},
	}
	answerCardWidget := declarative.Composite{
		AssignTo:   &q.answerCard,
		Visible:    false,
		Background: declarative.SolidColorBrush{Color: uiColSuccessSoft},
		Layout: declarative.VBox{
			Alignment:   declarative.AlignHNearVNear,
			MarginsZero: true,
			SpacingZero: true,
		},
		Children: []declarative.Widget{answerWidget, answerStripWidget},
	}
	return declarative.Composite{
		AssignTo:   &q.root,
		Background: uiThemeBgBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 24, Top: 8, Right: 24, Bottom: 14},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			// 搜索行：去掉重复的页内刷新按钮，页眉只保留一个刷新动作。
			declarative.Composite{
				AssignTo: &q.searchRow,
				MaxSize:  declarative.Size{Height: 32},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.LineEdit{AssignTo: &q.searchEdit, CueBanner: "搜索提问内容，按回车搜索…", StretchFactor: 1, MinSize: declarative.Size{Height: 32}},
					declarative.PushButton{AssignTo: &q.searchBtn, Text: "搜索", MinSize: declarative.Size{Width: 76, Height: 32}},
				},
			},
			// 筛选行：选项文案自带「全部…」，不再重复放行内标签。
			declarative.Composite{
				AssignTo: &q.filterRow,
				MaxSize:  declarative.Size{Height: 30},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 10},
				Children: []declarative.Widget{
					declarative.ComboBox{AssignTo: &q.statusCombo, Model: []string{"全部状态", "已回答", "未回答"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 112, Height: 30}},
					declarative.ComboBox{AssignTo: &q.typeCombo, Model: []string{"全部类型", "公开提问", "私密提问"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 112, Height: 30}},
					declarative.ComboBox{AssignTo: &q.readCombo, Model: []string{"全部阅读状态", "已读", "未读"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 126, Height: 30}},
					declarative.ComboBox{AssignTo: &q.sortCombo, Model: []string{"最新在前", "最早在前"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 112, Height: 30}},
					declarative.CheckBox{AssignTo: &q.reportedCheck, Text: "只看被举报"},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &q.resetFilterBtn, Text: "重置筛选", MinSize: declarative.Size{Height: 30}},
				},
			},
			declarative.Composite{
				AssignTo: &q.statsRow,
				MaxSize:  declarative.Size{Height: 28},
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{AssignTo: &q.statsLabel, Text: "加载中…", Font: uiSmallFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &q.moreBtn, Text: "加载更多", MinSize: declarative.Size{Height: 28}},
				},
			},
			declarative.HSplitter{
				AssignTo: &q.splitter,
				Children: []declarative.Widget{
					listWidget,
					declarative.Composite{
						AssignTo:      &q.detailPanel,
						StretchFactor: 60,
						MinSize:       declarative.Size{Width: 450, Height: 320},
						Background:    uiThemeSurfaceBrush(),
						Layout: declarative.VBox{
							Alignment: declarative.AlignHNearVNear,
							Margins:   declarative.Margins{Left: 18, Top: 12, Right: 16, Bottom: 10},
							Spacing:   5,
						},
						Children: []declarative.Widget{
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
								Children: []declarative.Widget{
									declarative.Label{AssignTo: &q.detailTitle, Text: "提问详情", Font: uiTitleFont},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &q.focusBtn, Text: "放大阅读", MinSize: declarative.Size{Width: 92, Height: 28}},
									declarative.PushButton{AssignTo: &q.nextUnreadBtn, Text: "下一未读", MinSize: declarative.Size{Width: 88, Height: 28}},
								},
							},
							declarative.Label{AssignTo: &q.detailMeta, Text: "请选择一条提问查看详情", Font: uiSmallFont},
							declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Label{Text: "▌", Font: uiSectionFont, TextColor: uiColAccent},
									declarative.Label{AssignTo: &q.questionTitle, Text: "提问", Font: uiSectionFont},
									declarative.Label{AssignTo: &q.askImagesLabel, Text: "", Font: uiSmallFont, Visible: false},
									declarative.HSpacer{},
									declarative.PushButton{AssignTo: &q.openAskImagesBtn, Text: "在浏览器打开", Visible: false, MinSize: declarative.Size{Height: 26}},
									declarative.PushButton{AssignTo: &q.copyQuestionBtn, Text: "复制", MinSize: declarative.Size{Height: 26}},
								},
							},
							questionCardWidget,
							declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
							q.detailTabs.widget(),
							declarative.Composite{
								AssignTo: &q.answerPanel,
								Layout:   declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Composite{
										Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
										Children: []declarative.Widget{
											declarative.Label{Text: "▌", Font: uiSectionFont, TextColor: uiColSuccess},
											declarative.Label{AssignTo: &q.answerTitle, Text: "回答", Font: uiSectionFont},
											declarative.Label{AssignTo: &q.answerHint, Text: "", Font: uiSmallFont},
											declarative.Label{AssignTo: &q.answerImagesLabel, Text: "", Font: uiSmallFont, Visible: false},
											declarative.HSpacer{},
											declarative.PushButton{AssignTo: &q.openAnswerImagesBtn, Text: "在浏览器打开", Visible: false, MinSize: declarative.Size{Height: 26}},
											declarative.PushButton{AssignTo: &q.copyAnswerBtn, Text: "复制", MinSize: declarative.Size{Height: 26}},
										},
									},
									answerCardWidget,
									declarative.TextEdit{
										AssignTo:   &q.answerEdit,
										Visible:    false,
										VScroll:    true,
										HScroll:    false,
										Background: uiThemeSurfaceBrush(),
										TextColor:  uiColText,
										MinSize:    declarative.Size{Height: 140},
										MaxSize:    declarative.Size{Height: 140},
									},
									declarative.Composite{
										AssignTo: &q.answerEditTools,
										Visible:  false,
										Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
										Children: []declarative.Widget{
											declarative.PushButton{AssignTo: &q.chooseImageBtn, Text: "添加图片…", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.pasteImageBtn, Text: "粘贴图片", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.clearImageBtn, Text: "清除", MinSize: declarative.Size{Height: 30}},
											declarative.Label{AssignTo: &q.answerImageLabel, Text: "未选择图片", Font: uiSmallFont},
											declarative.HSpacer{},
										},
									},
									declarative.Composite{
										Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
										Children: []declarative.Widget{
											declarative.PushButton{AssignTo: &q.editAnswerBtn, Text: "写回答", MinSize: declarative.Size{Width: 98, Height: 34}},
											declarative.PushButton{AssignTo: &q.answerBtn, Text: "发送回答 (Ctrl+Enter)", Visible: false, MinSize: declarative.Size{Width: 174, Height: 34}},
											declarative.PushButton{AssignTo: &q.cancelAnswerBtn, Text: "取消", Visible: false, MinSize: declarative.Size{Width: 68, Height: 34}},
											declarative.HSpacer{},
										},
									},
								},
							},
							declarative.Composite{
								AssignTo: &q.followUpPanel,
								Visible:  false,
								Layout:   declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
								Children: []declarative.Widget{
									declarative.Label{AssignTo: &q.followUpsLabel, Text: "暂无追问。", Font: uiSmallFont},
									followWidget,
									followUpPreviewWidget,
									declarative.Composite{
										AssignTo: &q.followUpComposer,
										Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
										Children: []declarative.Widget{
											declarative.TextEdit{
												AssignTo:      &q.followUpAnswerEdit,
												VScroll:       true,
												HScroll:       false,
												Background:    uiThemeSurfaceBrush(),
												TextColor:     uiColText,
												StretchFactor: 1,
												MinSize:       declarative.Size{Height: 44},
												MaxSize:       declarative.Size{Height: 44},
											},
											declarative.PushButton{AssignTo: &q.followUpAnswerBtn, Text: "发送回答 (Ctrl+Enter)", MinSize: declarative.Size{Width: 174, Height: 34}},
											declarative.HSpacer{},
										},
									},
								},
							},
							declarative.Composite{
								AssignTo: &q.managePanel,
								Visible:  false,
								Layout:   declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
								Children: []declarative.Widget{
									declarative.Composite{
										Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 6},
										Children: []declarative.Widget{
											declarative.PushButton{AssignTo: &q.readBtn, Text: "已读", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.unreadBtn, Text: "未读", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.pinBtn, Text: "置顶", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.privateBtn, Text: "设为私密", MinSize: declarative.Size{Height: 30}},
											declarative.PushButton{AssignTo: &q.deleteBtn, Text: "删除", MinSize: declarative.Size{Height: 30}},
											declarative.HSpacer{},
										},
									},
									declarative.Label{AssignTo: &q.manageHint, Text: "阅读标记、置顶与隐私设置只影响箱主后台。", Font: uiSmallFont},
								},
							},
							newUIFillSpacer(uiColSurface).widget(),
						},
					},
				},
			},
		},
	}
}

func (q *questionPage) bind() {
	onFilter := func() {
		if q.suppressFilterLoad {
			return
		}
		q.loadFirstPage()
	}
	q.table.CurrentIndexChanged().Attach(q.onSelectRow)
	q.searchBtn.Clicked().Attach(onFilter)
	q.searchEdit.EditingFinished().Attach(onFilter)
	q.moreBtn.Clicked().Attach(q.loadMore)
	q.statusCombo.CurrentIndexChanged().Attach(onFilter)
	q.typeCombo.CurrentIndexChanged().Attach(onFilter)
	q.readCombo.CurrentIndexChanged().Attach(onFilter)
	q.sortCombo.CurrentIndexChanged().Attach(onFilter)
	q.reportedCheck.Clicked().Attach(onFilter)
	q.resetFilterBtn.Clicked().Attach(q.resetFilters)

	q.chooseImageBtn.Clicked().Attach(q.chooseImage)
	q.pasteImageBtn.Clicked().Attach(q.pasteClipboardImage)
	q.clearImageBtn.Clicked().Attach(q.clearImage)
	q.editAnswerBtn.Clicked().Attach(q.startAnswerEdit)
	q.cancelAnswerBtn.Clicked().Attach(q.cancelAnswerEdit)
	q.answerBtn.Clicked().Attach(q.submitAnswer)
	q.answerEdit.TextChanged().Attach(q.scheduleAnswerDraftSave)
	q.followUpAnswerEdit.TextChanged().Attach(q.scheduleFollowUpDraftSave)
	attachSubmitShortcut(q.answerEdit, q.submitAnswer)
	attachSubmitShortcut(q.followUpAnswerEdit, q.submitFollowUpAnswer)
	q.openAskImagesBtn.Clicked().Attach(func() {
		if q.detail != nil {
			openURLs(q.detail.AskImages)
		}
	})
	q.openAnswerImagesBtn.Clicked().Attach(func() {
		if q.detail != nil {
			openURLs(q.detail.AnswerImages)
		}
	})
	q.copyQuestionBtn.Clicked().Attach(func() {
		if q.detail == nil {
			return
		}
		if err := walk.Clipboard().SetText(q.detail.Content); err != nil {
			showMessageBox(appTitle, "复制提问失败："+err.Error())
			return
		}
		q.app.setStatus("已复制提问原文（Markdown）")
	})
	q.copyAnswerBtn.Clicked().Attach(func() {
		if q.detail == nil || strings.TrimSpace(q.detail.Answer) == "" {
			return
		}
		if err := walk.Clipboard().SetText(q.detail.Answer); err != nil {
			showMessageBox(appTitle, "复制回答失败："+err.Error())
			return
		}
		q.app.setStatus("已复制回答原文（Markdown）")
	})
	q.followUpsTable.CurrentIndexChanged().Attach(q.onFollowUpSelect)
	q.followUpAnswerBtn.Clicked().Attach(q.submitFollowUpAnswer)
	q.readBtn.Clicked().Attach(q.markRead)
	q.unreadBtn.Clicked().Attach(q.markUnread)
	q.focusBtn.Clicked().Attach(func() { q.setFocusMode(!q.focusMode) })
	q.nextUnreadBtn.Clicked().Attach(q.nextUnread)
	q.pinBtn.Clicked().Attach(q.togglePin)
	q.privateBtn.Clicked().Attach(q.togglePrivate)
	q.deleteBtn.Clicked().Attach(q.deleteQuestion)

	uiStyleButton(q.searchBtn, uiButtonOutline)
	uiStyleButton(q.resetFilterBtn, uiButtonGhost)
	uiStyleButton(q.moreBtn, uiButtonGhost)
	uiStyleButton(q.focusBtn, uiButtonOutline)
	uiStyleButton(q.editAnswerBtn, uiButtonInk)
	uiStyleButton(q.answerBtn, uiButtonInk)
	uiStyleButton(q.cancelAnswerBtn, uiButtonOutline)
	uiStyleButton(q.pasteImageBtn, uiButtonOutline)
	uiStyleButton(q.copyQuestionBtn, uiButtonOutline)
	uiStyleButton(q.copyAnswerBtn, uiButtonOutline)
	uiStyleButton(q.followUpAnswerBtn, uiButtonInk)
	uiStyleButton(q.deleteBtn, uiButtonDanger)
	uiColorLabel(q.statsLabel, uiColMuted)
	uiColorLabel(q.detailMeta, uiColMuted)
	uiColorLabel(q.detailTitle, uiColText)
	uiColorLabel(q.questionTitle, uiColAccentText)
	uiColorLabel(q.answerTitle, uiColSuccess)
	uiColorLabel(q.answerHint, uiColSecondary)
	uiColorLabel(q.followUpsLabel, uiColMuted)
	uiColorLabel(q.manageHint, uiColMuted)
	uiColorLabel(q.answerImageLabel, uiColMuted)
	uiColorLabel(q.askImagesLabel, uiColMuted)
	uiColorLabel(q.answerImagesLabel, uiColMuted)
	q.moreBtn.SetEnabled(false)
	if q.questionCard != nil {
		q.questionCard.BoundsChanged().Attach(func() { uiRoundComposite(q.questionCard, 10) })
	}
	if q.answerCard != nil {
		q.answerCard.BoundsChanged().Attach(func() { uiRoundComposite(q.answerCard, 10) })
	}
	q.detailTabs.SetActive(0)
	q.setDetailTab(0)
	q.clearDetail("请选择一条提问查看详情")
}

func (q *questionPage) updateDetailTabs() {
	if q.detailTabs == nil {
		return
	}
	labels := []string{"回答", "追问", "管理"}
	if q.detail != nil && len(q.detail.FollowUps) > 0 {
		if q.detail.FollowUpLimit > 0 {
			labels[1] = fmt.Sprintf("追问 %d/%d", len(q.detail.FollowUps), q.detail.FollowUpLimit)
		} else {
			labels[1] = fmt.Sprintf("追问 %d", len(q.detail.FollowUps))
		}
	}
	q.detailTabs.SetItems(labels)
}

// setDetailTab 在「回答 / 追问 / 管理」之间切换，只显示当前任务面板。
// 先隐藏全部再显示目标，并暂停布局，避免 walk 把多个面板的高度相加。
func (q *questionPage) setDetailTab(index int) {
	if index < 0 || index > 2 {
		return
	}
	panels := []*walk.Composite{q.answerPanel, q.followUpPanel, q.managePanel}
	if q.app != nil && q.app.win != nil {
		q.app.win.SetSuspended(true)
	}
	for _, p := range panels {
		if p != nil {
			p.SetVisible(false)
		}
	}
	if panels[index] != nil {
		panels[index].SetVisible(true)
	}
	if q.app != nil && q.app.win != nil {
		q.app.win.SetSuspended(false)
	}
	if q.detailTabs != nil {
		q.detailTabs.SetActive(index)
	}
}

// setFocusMode 切换「放大阅读」：隐藏筛选区、提问列表和详情标签页，
// 让当前选中的提问与回答占满整页宽高；退出后恢复列表与筛选条件。
func (q *questionPage) setFocusMode(on bool) {
	if on && (q.detail == nil || q.currentID == 0) {
		return
	}
	if q.focusMode == on {
		return
	}
	if on {
		// 专注阅读只保留提问与回答，先回到「回答」面板。
		q.setDetailTab(0)
	}
	q.focusMode = on
	if q.app != nil && q.app.win != nil {
		q.app.win.SetSuspended(true)
	}
	if q.searchRow != nil {
		q.searchRow.SetVisible(!on)
	}
	if q.filterRow != nil {
		q.filterRow.SetVisible(!on)
	}
	if q.statsRow != nil {
		q.statsRow.SetVisible(!on)
	}
	if q.table != nil && q.table.cw != nil {
		q.table.cw.SetVisible(!on)
	}
	if q.detailTabs != nil && q.detailTabs.cw != nil {
		q.detailTabs.cw.SetVisible(!on)
	}
	if q.focusBtn != nil {
		if on {
			_ = q.focusBtn.SetText("返回列表")
		} else {
			_ = q.focusBtn.SetText("放大阅读")
		}
		q.focusBtn.SetEnabled(q.detail != nil)
	}
	if q.app != nil && q.app.win != nil {
		q.app.win.SetSuspended(false)
	}
	if !on && q.table != nil && q.table.cw != nil {
		_ = q.table.cw.SetFocus()
	}
}

func (q *questionPage) refreshAnswerPanel() {
	if q.answerPanel == nil {
		return
	}
	d := q.detail
	hasDetail := d != nil
	composing := hasDetail && q.answerComposing
	answered := hasDetail && d.IsAnswered
	if q.copyQuestionBtn != nil {
		q.copyQuestionBtn.SetEnabled(hasDetail)
	}
	if q.copyAnswerBtn != nil {
		q.copyAnswerBtn.SetEnabled(hasDetail && strings.TrimSpace(d.Answer) != "")
	}
	if q.answerEdit != nil {
		_ = q.answerEdit.SetReadOnly(!composing)
		q.answerEdit.SetEnabled(composing)
		q.answerEdit.SetVisible(composing)
	}
	answerVisible := answered && !composing
	if q.answerCard != nil {
		q.answerCard.SetVisible(answerVisible)
	}
	if q.answerView != nil && q.answerView.cw != nil {
		q.answerView.cw.SetVisible(answerVisible && strings.TrimSpace(d.Answer) != "")
	}
	if q.answerImagesStrip != nil && q.answerImagesStrip.cw != nil {
		q.answerImagesStrip.cw.SetVisible(answerVisible && len(d.AnswerImages) > 0)
	}
	if q.answerEditTools != nil {
		q.answerEditTools.SetVisible(composing)
	}
	if q.editAnswerBtn != nil {
		q.editAnswerBtn.SetVisible(hasDetail && !composing)
		q.editAnswerBtn.SetEnabled(hasDetail && !composing)
		if answered {
			_ = q.editAnswerBtn.SetText("修改回答")
		} else {
			_ = q.editAnswerBtn.SetText("写回答")
		}
	}
	if q.answerBtn != nil {
		q.answerBtn.SetVisible(composing)
		q.answerBtn.SetEnabled(composing)
	}
	if q.cancelAnswerBtn != nil {
		q.cancelAnswerBtn.SetVisible(composing)
		q.cancelAnswerBtn.SetEnabled(composing)
	}
	if q.chooseImageBtn != nil {
		q.chooseImageBtn.SetEnabled(composing)
	}
	if q.pasteImageBtn != nil {
		q.pasteImageBtn.SetEnabled(composing)
	}
	if q.clearImageBtn != nil {
		q.clearImageBtn.SetEnabled(composing)
	}
	switch {
	case !hasDetail:
		_ = q.answerHint.SetText("选择一条提问后查看或撰写回答。")
	case composing:
		_ = q.answerHint.SetText("正在编辑")
	case answered:
		_ = q.answerHint.SetText("已发布")
	default:
		_ = q.answerHint.SetText("还没有回答")
	}
	if hasDetail && len(d.AnswerImages) > 0 {
		_ = q.answerImagesLabel.SetText(fmt.Sprintf("回答图片 %d 张", len(d.AnswerImages)))
		q.answerImagesLabel.SetVisible(true)
		q.openAnswerImagesBtn.SetVisible(true)
		q.openAnswerImagesBtn.SetEnabled(true)
	} else {
		_ = q.answerImagesLabel.SetText("")
		// 清空文本后必须隐藏标签：walk 不会因 SetText("") 重新布局，
		// 残留的空标签会压在右侧按钮上，挡掉点击并抹掉按钮文字。
		q.answerImagesLabel.SetVisible(false)
		q.openAnswerImagesBtn.SetVisible(false)
		q.openAnswerImagesBtn.SetEnabled(false)
	}
	q.refreshReadingSizing()
}

// refreshReadingSizing 在回答区的显隐或正文高度变化后，重新计算卡片高度上限和布局权重。
func (q *questionPage) refreshReadingSizing() {
	if q.answerView != nil && q.answerView.cw != nil && q.answerView.cw.Visible() {
		q.answerView.fitHeightToContent()
	}
	q.updateReadingStretch()
}

func (q *questionPage) onContentViewFit(height, minHeight int) {
	q.contentFitH, q.contentFitMin = height, minHeight
	q.updateReadingStretch()
}

func (q *questionPage) onAnswerViewFit(height, minHeight int) {
	q.answerFitH, q.answerFitMin = height, minHeight
	q.updateReadingStretch()
}

func (q *questionPage) visibleImageStripHeight(strip *uiImageStrip) int {
	if strip == nil || strip.cw == nil || !strip.cw.Visible() {
		return 0
	}
	if h := strip.cw.BoundsPixels().Height; h > 0 {
		return h
	}
	return walk.IntFrom96DPI(74, strip.cw.DPI())
}

// updateReadingStretch 依据正文实际需要的高度，为提问卡和回答面板分配伸展权重：
// 内容短时不抢占剩余高度；内容长时只长到自己的自然高度；
// 两块内容都吃完后，多余高度由详情面板底部的填充控件统一吸收，不再散成行间空白。
func (q *questionPage) updateReadingStretch() {
	if q.detailPanel == nil || q.questionCard == nil || q.answerPanel == nil || q.contentView == nil || q.contentView.cw == nil {
		return
	}
	contentTarget := q.contentFitH
	if contentTarget <= 0 {
		contentTarget = walk.IntFrom96DPI(68, q.contentView.cw.DPI())
	}
	contentTarget += q.visibleImageStripHeight(q.askImagesStrip)
	_ = q.questionCard.SetMinMaxSizePixels(walk.Size{}, walk.Size{Height: contentTarget})

	answerGrowth := 0
	answerVisible := q.answerCard != nil && q.answerCard.Visible()
	if answerVisible {
		answerTarget := q.answerFitH
		if answerTarget <= 0 {
			answerTarget = walk.IntFrom96DPI(76, q.answerView.cw.DPI())
		}
		answerTarget += q.visibleImageStripHeight(q.answerImagesStrip)
		_ = q.answerCard.SetMinMaxSizePixels(walk.Size{}, walk.Size{Height: answerTarget})
		if g := q.answerFitH - q.answerFitMin; g > 0 {
			answerGrowth = g
		}
	}

	panelMin := q.answerPanel.MinSizeHint().Height
	_ = q.answerPanel.SetMinMaxSizePixels(walk.Size{}, walk.Size{Height: panelMin + answerGrowth})

	contentGrowth := 0
	if q.questionCard.Visible() {
		if g := q.contentFitH - q.contentFitMin; g > 0 {
			contentGrowth = g
		}
	}
	contentFactor, answerFactor := 1, 1
	if contentGrowth > 0 {
		contentFactor = contentGrowth*100 + 1
	}
	if answerGrowth > 0 {
		answerFactor = answerGrowth*100 + 1
	}
	q.setReadingStretch(contentFactor, answerFactor)
}

func (q *questionPage) setReadingStretch(contentFactor, answerFactor int) {
	set := func(w walk.Widget, factor int) {
		if w == nil {
			return
		}
		parent := w.Parent()
		if parent == nil {
			return
		}
		if l, ok := parent.Layout().(interface {
			SetStretchFactor(walk.Widget, int) error
		}); ok {
			_ = l.SetStretchFactor(w, factor)
		}
	}
	if q.questionCard != nil {
		set(q.questionCard, contentFactor)
	}
	if q.answerPanel != nil {
		set(q.answerPanel, answerFactor)
	}
}

func (q *questionPage) refreshFollowUpPanel() {
	if q.followUpPanel == nil {
		return
	}
	hasFollowUps := q.detail != nil && len(q.detail.FollowUps) > 0
	if q.followUpComposer != nil {
		q.followUpComposer.SetVisible(hasFollowUps)
	}
	if q.followUpAnswerEdit != nil {
		q.followUpAnswerEdit.SetEnabled(hasFollowUps)
	}
	if q.followUpAnswerBtn != nil {
		q.followUpAnswerBtn.SetEnabled(hasFollowUps && q.selectedFollowUpID != 0)
	}
	if hasFollowUps {
		if q.detail.FollowUpLimit > 0 {
			_ = q.followUpsLabel.SetText(fmt.Sprintf("共 %d 条追问，上限 %d 条；选中一条后可在下方回复。", len(q.detail.FollowUps), q.detail.FollowUpLimit))
		} else {
			_ = q.followUpsLabel.SetText(fmt.Sprintf("共 %d 条追问；选中一条后可在下方回复。", len(q.detail.FollowUps)))
		}
	} else {
		_ = q.followUpsLabel.SetText("暂无追问。")
	}
}

func (q *questionPage) startAnswerEdit() {
	if q.detail == nil {
		return
	}
	q.answerComposing = true
	text := q.detail.Answer
	restored := false
	if q.app != nil && q.app.drafts != nil {
		if draft := q.app.drafts.Answer(q.detail.ID); draft != "" && draft != q.detail.Answer {
			text = draft
			restored = true
		}
	}
	_ = q.answerEdit.SetText(text)
	if restored {
		q.app.setStatus(fmt.Sprintf("已恢复提问 #%d 的上次回答草稿", q.detail.ID))
	}
	if q.detailTabs != nil {
		q.setDetailTab(0)
	}
	q.refreshAnswerPanel()
	if q.answerEdit != nil {
		_ = q.answerEdit.SetFocus()
	}
}

func (q *questionPage) cancelAnswerEdit() {
	if q.detail != nil {
		q.clearAnswerDraft(q.detail.ID)
	}
	q.answerComposing = false
	if q.detail != nil {
		_ = q.answerEdit.SetText(q.detail.Answer)
	}
	q.clearImage()
	q.refreshAnswerPanel()
}

func (q *questionPage) scheduleAnswerDraftSave() {
	if q.app == nil || q.app.drafts == nil || q.detail == nil || !q.answerComposing || q.answerEdit == nil {
		return
	}
	id := q.detail.ID
	text := q.answerEdit.Text()
	if text == q.detail.Answer {
		q.clearAnswerDraft(id)
		return
	}
	q.answerDraftGen++
	gen := q.answerDraftGen
	if q.answerDraftTimer != nil {
		q.answerDraftTimer.Stop()
	}
	q.answerDraftTimer = time.AfterFunc(500*time.Millisecond, func() {
		q.app.runOnUI(func() {
			if q.app.closed.Load() || gen != q.answerDraftGen {
				return
			}
			_ = q.app.drafts.SetAnswer(id, text)
		})
	})
}

func (q *questionPage) flushAnswerDraft() {
	q.answerDraftGen++
	if q.answerDraftTimer != nil {
		q.answerDraftTimer.Stop()
		q.answerDraftTimer = nil
	}
	if q.app == nil || q.app.drafts == nil || q.detail == nil || !q.answerComposing || q.answerEdit == nil {
		return
	}
	_ = q.app.drafts.SetAnswer(q.detail.ID, q.answerEdit.Text())
}

func (q *questionPage) clearAnswerDraft(id uint) {
	q.answerDraftGen++
	if q.answerDraftTimer != nil {
		q.answerDraftTimer.Stop()
		q.answerDraftTimer = nil
	}
	if q.app != nil && q.app.drafts != nil {
		_ = q.app.drafts.ClearAnswer(id)
	}
}

func (q *questionPage) scheduleFollowUpDraftSave() {
	if q.app == nil || q.app.drafts == nil || q.detail == nil || q.selectedFollowUpID == 0 || q.followUpAnswerEdit == nil {
		return
	}
	qid, fid := q.detail.ID, q.selectedFollowUpID
	text := q.followUpAnswerEdit.Text()
	q.followUpDraftGen++
	gen := q.followUpDraftGen
	if q.followUpDraftTimer != nil {
		q.followUpDraftTimer.Stop()
	}
	q.followUpDraftTimer = time.AfterFunc(500*time.Millisecond, func() {
		q.app.runOnUI(func() {
			if q.app.closed.Load() || gen != q.followUpDraftGen {
				return
			}
			_ = q.app.drafts.SetFollowUp(qid, fid, text)
		})
	})
}

func (q *questionPage) flushFollowUpDraft() {
	q.followUpDraftGen++
	if q.followUpDraftTimer != nil {
		q.followUpDraftTimer.Stop()
		q.followUpDraftTimer = nil
	}
	if q.app == nil || q.app.drafts == nil || q.detail == nil || q.selectedFollowUpID == 0 || q.followUpAnswerEdit == nil {
		return
	}
	_ = q.app.drafts.SetFollowUp(q.detail.ID, q.selectedFollowUpID, q.followUpAnswerEdit.Text())
}

func (q *questionPage) clearFollowUpDraft(questionID, followUpID uint) {
	q.followUpDraftGen++
	if q.followUpDraftTimer != nil {
		q.followUpDraftTimer.Stop()
		q.followUpDraftTimer = nil
	}
	if q.app != nil && q.app.drafts != nil {
		_ = q.app.drafts.ClearFollowUp(questionID, followUpID)
	}
}

func (q *questionPage) followUpEditorText(questionID uint, fu clientFollowUpItem) string {
	if q.app != nil && q.app.drafts != nil {
		if draft := q.app.drafts.FollowUp(questionID, fu.ID); draft != "" && draft != fu.Answer {
			return draft
		}
	}
	return fu.Answer
}

func (q *questionPage) applyLimits(p *clientProfile) {
	if p == nil || q.answerEdit == nil {
		return
	}
	q.answerLimit = p.Limits.AnswerContentLen
	// 与服务端 ClientQuestionAnswerFollowUp 对齐：追问回答和主回答共用
	// answer_content_len；followup_content_len 是访客新增追问时的提问长度。
	q.followUpLimit = p.Limits.AnswerContentLen
	if q.answerLimit > 0 {
		q.answerEdit.SetMaxLength(q.answerLimit)
	}
	if q.followUpLimit > 0 {
		q.followUpAnswerEdit.SetMaxLength(q.followUpLimit)
	}
}

func comboIndexValue(cb *walk.ComboBox, values []string) string {
	if cb == nil {
		return values[0]
	}
	idx := cb.CurrentIndex()
	if idx < 0 || idx >= len(values) {
		return values[0]
	}
	return values[idx]
}

func (q *questionPage) resetFilters() {
	q.suppressFilterLoad = true
	if q.statusCombo != nil {
		q.statusCombo.SetCurrentIndex(0)
	}
	if q.typeCombo != nil {
		q.typeCombo.SetCurrentIndex(0)
	}
	if q.readCombo != nil {
		q.readCombo.SetCurrentIndex(0)
	}
	if q.sortCombo != nil {
		q.sortCombo.SetCurrentIndex(0)
	}
	if q.reportedCheck != nil {
		q.reportedCheck.SetChecked(false)
	}
	if q.searchEdit != nil {
		_ = q.searchEdit.SetText("")
	}
	q.suppressFilterLoad = false
	q.loadFirstPage()
}

func (q *questionPage) currentFilter() clientQuestionListFilter {
	return clientQuestionListFilter{
		Status:   comboIndexValue(q.statusCombo, []string{"all", "answered", "unanswered"}),
		Type:     comboIndexValue(q.typeCombo, []string{"all", "public", "private_question"}),
		Read:     comboIndexValue(q.readCombo, []string{"all", "read", "unread"}),
		Reported: q.reportedCheck.Checked(),
		Sort:     comboIndexValue(q.sortCombo, []string{"latest", "oldest"}),
		Query:    q.searchEdit.Text(),
		Limit:    50,
	}
}

func (q *questionPage) updateStatsLabel() {
	if q.statsLabel == nil {
		return
	}
	if q.stats == nil {
		_ = q.statsLabel.SetText(fmt.Sprintf("共 %d 条", len(q.items)))
		return
	}
	s := q.stats
	_ = q.statsLabel.SetText(fmt.Sprintf("共 %d 条  ·  待回答 %d  ·  未读 %d", s.Total, s.Unanswered, s.Unread))
	if q.app != nil && q.app.nav != nil {
		q.app.nav.SetUnread(s.Unread)
	}
}

func (q *questionPage) loadFirstPage() {
	if q.app == nil || q.app.closed.Load() {
		return
	}
	filter := q.currentFilter()
	if q.listLoading && q.listKey == filter {
		return
	}
	if q.listCancel != nil {
		q.listCancel()
	}
	q.listSeq++
	seq := q.listSeq
	q.listLoading = true
	q.listKey = filter
	q.app.setStatus("正在加载提问列表…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	q.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := q.app.api.ListQuestions(ctx, filter)
		q.app.runOnUI(func() {
			if q.app.closed.Load() || seq != q.listSeq {
				return
			}
			q.listLoading = false
			q.listCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				_ = q.statsLabel.SetText("加载失败：" + err.Error())
				q.app.setStatus("加载提问列表失败：" + err.Error())
				return
			}
			q.items = append([]clientQuestionListItem(nil), resp.Items...)
			q.stats = resp.Stats
			q.nextCursor = resp.NextCursor
			q.hasMore = resp.HasMore
			q.loaded = true
			q.model.setRows(q.items)
			q.moreBtn.SetEnabled(q.hasMore && q.nextCursor != "")
			q.updateStatsLabel()
			q.app.setStatus(fmt.Sprintf("已加载 %d 条提问", len(q.items)))
			if q.currentID != 0 {
				q.selectRowForID(q.currentID)
			}
			if pending := q.pendingOpenID; pending != 0 {
				q.pendingOpenID = 0
				q.openQuestionNow(pending)
			}
		})
	}()
}

func (q *questionPage) loadMore() {
	if q.app == nil || q.app.closed.Load() || !q.hasMore || q.nextCursor == "" || q.listLoading {
		return
	}
	if q.listCancel != nil {
		q.listCancel()
	}
	q.listSeq++
	seq := q.listSeq
	filter := q.currentFilter()
	filter.Cursor = q.nextCursor
	q.listLoading = true
	q.listKey = filter
	q.moreBtn.SetEnabled(false)
	q.app.setStatus("正在加载更多提问…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	q.listCancel = cancel
	go func() {
		defer cancel()
		resp, err := q.app.api.ListQuestions(ctx, filter)
		q.app.runOnUI(func() {
			if q.app.closed.Load() || seq != q.listSeq {
				return
			}
			q.listLoading = false
			q.listCancel = nil
			if err != nil {
				q.moreBtn.SetEnabled(true)
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "加载更多失败："+err.Error())
				q.app.setStatus("加载更多失败")
				return
			}
			q.items = append(q.items, resp.Items...)
			q.nextCursor = resp.NextCursor
			q.hasMore = resp.HasMore
			q.model.setRows(q.items)
			q.moreBtn.SetEnabled(q.hasMore && q.nextCursor != "")
			if q.currentID != 0 {
				q.selectRowForID(q.currentID)
			}
			q.app.setStatus(fmt.Sprintf("已加载 %d 条提问", len(q.items)))
		})
	}()
}

func (q *questionPage) selectRowForID(id uint) {
	for i, it := range q.items {
		if it.ID == id {
			q.suppressSelect = true
			_ = q.table.SetCurrentIndex(i)
			q.table.EnsureItemVisible(i)
			q.suppressSelect = false
			return
		}
	}
}

func (q *questionPage) onSelectRow() {
	if q.suppressSelect {
		return
	}
	idx := q.table.CurrentIndex()
	if idx < 0 || idx >= len(q.items) {
		return
	}
	id := q.items[idx].ID
	if id == q.currentID && q.detail != nil {
		return
	}
	q.loadDetail(id)
}

func (q *questionPage) openQuestion(id uint) {
	if q.loaded {
		for _, it := range q.items {
			if it.ID == id {
				q.pendingOpenID = 0
				q.openQuestionNow(id)
				return
			}
		}
	}
	q.pendingOpenID = id
	q.loadFirstPage()
}

func (q *questionPage) openQuestionNow(id uint) {
	q.selectRowForID(id)
	q.loadDetail(id)
}

func (q *questionPage) loadDetail(id uint) {
	if q.app == nil || q.app.closed.Load() {
		return
	}
	if q.detailLoading && q.currentID == id {
		return
	}
	q.flushAnswerDraft()
	q.flushFollowUpDraft()
	if q.detailCancel != nil {
		q.detailCancel()
	}
	q.detailSeq++
	seq := q.detailSeq
	q.detailLoading = true
	q.currentID = id
	q.answerComposing = false
	q.setDetailTab(0)
	if q.detailTitle != nil {
		_ = q.detailTitle.SetText(fmt.Sprintf("提问 #%d", id))
	}
	_ = q.detailMeta.SetText("正在加载详情…")
	q.app.setStatus("正在加载提问详情…")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	q.detailCancel = cancel
	go func() {
		defer cancel()
		d, err := q.app.api.GetQuestion(ctx, id)
		q.app.runOnUI(func() {
			if q.app.closed.Load() || seq != q.detailSeq {
				return
			}
			q.detailLoading = false
			q.detailCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				_ = q.detailMeta.SetText("加载失败：" + err.Error())
				q.app.setStatus("加载提问详情失败：" + err.Error())
				return
			}
			q.applyDetail(d)
			q.app.setStatus(fmt.Sprintf("已打开提问 #%d", id))
		})
	}()
}

func (q *questionPage) applyDetail(d *clientQuestionDetail) {
	if d == nil {
		return
	}
	normalizeQuestionDetail(d)
	q.detail = d
	q.currentID = d.ID
	if q.questionCard != nil {
		q.questionCard.SetVisible(true)
	}
	if q.detailTitle != nil {
		_ = q.detailTitle.SetText(fmt.Sprintf("提问 #%d", d.ID))
	}
	q.contentView.SetText(d.Content)
	q.answerView.SetText(d.Answer)
	q.askImagesStrip.SetURLs(d.AskImages)
	q.answerImagesStrip.SetURLs(d.AnswerImages)
	if len(d.AskImages) > 0 {
		_ = q.askImagesLabel.SetText(fmt.Sprintf("图片 %d 张", len(d.AskImages)))
		q.askImagesLabel.SetVisible(true)
		q.openAskImagesBtn.SetVisible(true)
		q.openAskImagesBtn.SetEnabled(true)
		q.askImagesStrip.cw.SetVisible(true)
	} else {
		_ = q.askImagesLabel.SetText("")
		q.askImagesLabel.SetVisible(false)
		q.openAskImagesBtn.SetVisible(false)
		q.openAskImagesBtn.SetEnabled(false)
		q.askImagesStrip.cw.SetVisible(false)
	}
	_ = q.answerEdit.SetText(d.Answer)
	if d.IsAnswered {
		_ = q.answerBtn.SetText("更新回答 (Ctrl+Enter)")
	} else {
		_ = q.answerBtn.SetText("发送回答 (Ctrl+Enter)")
	}
	q.followUpModel.setRows(d.FollowUps)
	q.selectedFollowUpID = 0
	_ = q.followUpAnswerEdit.SetText("")
	q.showFollowUpPreview(nil)
	q.updateDetailTabs()
	q.clearImage()
	q.setDetailControlsEnabled(true)
	q.refreshDetailFlags()
}

func (q *questionPage) refreshDetailFlags() {
	d := q.detail
	if d == nil {
		return
	}
	status := "未回答"
	if d.IsAnswered {
		status = "已回答"
	}
	readText := "未读"
	if d.IsRead {
		readText = "已读"
	}
	privacy := "公开"
	if d.IsPrivate {
		privacy = "私密"
	}
	meta := fmt.Sprintf("%s  ·  %s  ·  %s  ·  %s", d.CreatedAt.Local().Format("2006-01-02 15:04"), status, readText, privacy)
	if d.IsPinned {
		meta += " · 置顶"
	}
	if d.ReportCount > 0 {
		meta += fmt.Sprintf(" · 被举报 %d 次", d.ReportCount)
	}
	_ = q.detailMeta.SetText(meta)
	if d.IsPinned {
		_ = q.pinBtn.SetText("取消置顶")
	} else {
		_ = q.pinBtn.SetText("置顶")
	}
	if d.IsPrivate {
		_ = q.privateBtn.SetText("设为公开")
	} else {
		_ = q.privateBtn.SetText("设为私密")
	}
	q.unreadBtn.SetEnabled(!d.IsAnswered)
	q.readBtn.SetEnabled(!d.IsRead)
}

func (q *questionPage) setDetailControlsEnabled(on bool) {
	q.readBtn.SetEnabled(on)
	q.unreadBtn.SetEnabled(on)
	q.nextUnreadBtn.SetEnabled(on)
	if q.focusBtn != nil {
		q.focusBtn.SetEnabled(on)
	}
	q.pinBtn.SetEnabled(on)
	q.privateBtn.SetEnabled(on)
	q.deleteBtn.SetEnabled(on)
	q.refreshAnswerPanel()
	q.refreshFollowUpPanel()
}

func (q *questionPage) clearDetail(msg string) {
	q.flushAnswerDraft()
	q.flushFollowUpDraft()
	if q.detailCancel != nil {
		q.detailCancel()
		q.detailCancel = nil
	}
	q.detailSeq++
	q.detailLoading = false
	q.detail = nil
	q.currentID = 0
	q.answerComposing = false
	if q.questionCard != nil {
		q.questionCard.SetVisible(false)
	}
	if q.detailTitle != nil {
		_ = q.detailTitle.SetText("提问详情")
	}
	_ = q.detailMeta.SetText(msg)
	q.contentView.SetText("")
	q.answerView.SetText("")
	_ = q.answerEdit.SetText("")
	_ = q.askImagesLabel.SetText("")
	q.askImagesLabel.SetVisible(false)
	q.openAskImagesBtn.SetVisible(false)
	q.openAskImagesBtn.SetEnabled(false)
	_ = q.answerImagesLabel.SetText("")
	q.answerImagesLabel.SetVisible(false)
	q.openAnswerImagesBtn.SetVisible(false)
	q.openAnswerImagesBtn.SetEnabled(false)
	q.askImagesStrip.cw.SetVisible(false)
	q.answerImagesStrip.cw.SetVisible(false)
	q.askImagesStrip.SetURLs(nil)
	q.answerImagesStrip.SetURLs(nil)
	q.followUpModel.setRows(nil)
	q.selectedFollowUpID = 0
	_ = q.followUpAnswerEdit.SetText("")
	q.showFollowUpPreview(nil)
	q.followUpAnswerBtn.SetEnabled(false)
	_ = q.pinBtn.SetText("置顶")
	_ = q.privateBtn.SetText("设为私密")
	q.clearImage()
	q.updateDetailTabs()
	q.setDetailTab(0)
	q.setDetailControlsEnabled(false)
	q.setFocusMode(false)
}

func (q *questionPage) clearImage() {
	if q.answerImageTemp != "" {
		_ = os.Remove(q.answerImageTemp)
		q.answerImageTemp = ""
	}
	q.answerImagePath = ""
	if q.answerImageLabel != nil {
		_ = q.answerImageLabel.SetText("未选择图片")
	}
}

func (q *questionPage) chooseImage() {
	dlg := new(walk.FileDialog)
	dlg.Title = "选择回答图片"
	dlg.Filter = "图片 (*.png;*.jpg;*.jpeg;*.webp;*.gif)|*.png;*.jpg;*.jpeg;*.webp;*.gif|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	ok, err := dlg.ShowOpen(q.app.win)
	if err != nil {
		showMessageBox(appTitle, "选择图片失败："+err.Error())
		return
	}
	if !ok {
		return
	}
	q.setAnswerImage(dlg.FilePath, false)
}

func (q *questionPage) setAnswerImage(path string, fromClipboard bool) {
	if err := validateUploadImageFile(path); err != nil {
		if fromClipboard {
			_ = os.Remove(path)
		}
		showMessageBox(appTitle, err.Error())
		return
	}
	q.clearImage()
	q.answerImagePath = path
	if fromClipboard {
		q.answerImageTemp = path
	}
	if fromClipboard {
		_ = q.answerImageLabel.SetText("剪贴板图片")
	} else {
		_ = q.answerImageLabel.SetText(filepath.Base(path))
	}
}

func (q *questionPage) pasteClipboardImage() {
	path, err := clipboardImageTempFile()
	if err != nil {
		showMessageBox(appTitle, "读取剪贴板图片失败："+err.Error())
		return
	}
	q.setAnswerImage(path, true)
}

func (q *questionPage) submitAnswer() {
	if q.detail == nil || q.currentID == 0 {
		showMessageBox(appTitle, "请先选择一条提问。")
		return
	}
	if q.answerBtn != nil && !q.answerBtn.Enabled() {
		return
	}
	answer := strings.TrimSpace(q.answerEdit.Text())
	if answer == "" {
		showMessageBox(appTitle, "回答内容不能为空。")
		return
	}
	if q.answerLimit > 0 && len([]rune(answer)) > q.answerLimit {
		showMessageBox(appTitle, fmt.Sprintf("回答内容不能超过 %d 个字符。", q.answerLimit))
		return
	}
	id := q.currentID
	imagePath := q.answerImagePath
	q.sendAnswer(id, answer, imagePath, false)
}

func (q *questionPage) sendAnswer(id uint, answer, imagePath string, force bool) {
	q.answerBtn.SetEnabled(false)
	q.app.setStatus("正在发布回答…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		msg, d, err := q.app.api.AnswerQuestion(ctx, id, answer, imagePath, force)
		q.app.runOnUI(func() {
			if q.app.closed.Load() {
				return
			}
			q.answerBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				if isEditConflict(err) {
					if confirmMessageBox(appTitle, "这道提问的回答已在其他设备更新。\n\n是：用我刚才编辑的内容明确覆盖；\n否：放弃本次编辑并加载最新回答。") {
						q.sendAnswer(id, answer, imagePath, true)
						return
					}
					q.answerComposing = false
					q.clearAnswerDraft(id)
					q.clearImage()
					q.loadDetail(id)
					q.app.setStatus("已加载其他设备的最新回答")
					return
				}
				showMessageBox(appTitle, "发布回答失败："+err.Error())
				q.app.setStatus("发布回答失败")
				return
			}
			if d != nil {
				q.updateItemFromDetail(d)
				if q.currentID == id {
					q.answerComposing = false
					q.clearAnswerDraft(id)
					q.applyDetail(d)
				}
			}
			if strings.TrimSpace(msg) != "" {
				q.app.setStatus(msg)
			} else {
				q.app.setStatus("回答已发布")
			}
		})
	}()
}

func (q *questionPage) onFollowUpSelect() {
	if q.suppressFollowUp || q.detail == nil {
		return
	}
	q.flushFollowUpDraft()
	idx := q.followUpsTable.CurrentIndex()
	if idx < 0 || idx >= len(q.detail.FollowUps) {
		q.selectedFollowUpID = 0
		_ = q.followUpAnswerEdit.SetText("")
		q.followUpAnswerBtn.SetEnabled(false)
		q.showFollowUpPreview(nil)
		return
	}
	fu := q.detail.FollowUps[idx]
	q.selectedFollowUpID = fu.ID
	_ = q.followUpAnswerEdit.SetText(q.followUpEditorText(q.detail.ID, fu))
	q.followUpAnswerBtn.SetEnabled(true)
	q.showFollowUpPreview(&fu)
}

func (q *questionPage) selectFollowUpByID(id uint) {
	if q.detail == nil {
		return
	}
	for i, fu := range q.detail.FollowUps {
		if fu.ID == id {
			if q.selectedFollowUpID != id {
				q.flushFollowUpDraft()
			}
			q.suppressFollowUp = true
			_ = q.followUpsTable.SetCurrentIndex(i)
			q.followUpsTable.EnsureItemVisible(i)
			q.suppressFollowUp = false
			q.selectedFollowUpID = id
			_ = q.followUpAnswerEdit.SetText(q.followUpEditorText(q.detail.ID, fu))
			q.followUpAnswerBtn.SetEnabled(true)
			q.showFollowUpPreview(&fu)
			return
		}
	}
}

// showFollowUpPreview 在选中追问后显示渲染后的回答；输入框仍保留原始 Markdown 供修改。
func (q *questionPage) showFollowUpPreview(fu *clientFollowUpItem) {
	if q.followUpPreview == nil || q.followUpPreview.cw == nil {
		return
	}
	if fu == nil || strings.TrimSpace(fu.Answer) == "" {
		q.followUpPreview.cw.SetVisible(false)
		return
	}
	q.followUpPreview.SetText(fu.Answer)
	q.followUpPreview.cw.SetVisible(true)
}

func (q *questionPage) submitFollowUpAnswer() {
	if q.detail == nil || q.currentID == 0 {
		showMessageBox(appTitle, "请先选择一条提问。")
		return
	}
	if q.followUpAnswerBtn != nil && !q.followUpAnswerBtn.Enabled() {
		return
	}
	if q.selectedFollowUpID == 0 {
		showMessageBox(appTitle, "请先在追问列表中选择一条追问。")
		return
	}
	answer := strings.TrimSpace(q.followUpAnswerEdit.Text())
	if answer == "" {
		showMessageBox(appTitle, "追问回答内容不能为空。")
		return
	}
	if q.followUpLimit > 0 && len([]rune(answer)) > q.followUpLimit {
		showMessageBox(appTitle, fmt.Sprintf("追问回答不能超过 %d 个字符。", q.followUpLimit))
		return
	}
	questionID := q.currentID
	followUpID := q.selectedFollowUpID
	q.sendFollowUpAnswer(questionID, followUpID, answer, false)
}

func (q *questionPage) sendFollowUpAnswer(questionID, followUpID uint, answer string, force bool) {
	q.followUpAnswerBtn.SetEnabled(false)
	q.app.setStatus("正在发布追问回答…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		msg, d, err := q.app.api.AnswerFollowUp(ctx, questionID, followUpID, answer, force)
		q.app.runOnUI(func() {
			if q.app.closed.Load() {
				return
			}
			if err != nil {
				q.followUpAnswerBtn.SetEnabled(true)
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				if isEditConflict(err) {
					if confirmMessageBox(appTitle, "这条追问的回答已在其他设备更新。\n\n是：用我刚才编辑的内容明确覆盖；\n否：放弃本次编辑并加载最新回答。") {
						q.sendFollowUpAnswer(questionID, followUpID, answer, true)
						return
					}
					q.clearFollowUpDraft(questionID, followUpID)
					q.loadDetail(questionID)
					q.app.setStatus("已加载其他设备的最新追问回答")
					return
				}
				showMessageBox(appTitle, "发布追问回答失败："+err.Error())
				q.app.setStatus("发布追问回答失败")
				return
			}
			if d != nil {
				q.updateItemFromDetail(d)
				if q.currentID == questionID {
					q.clearFollowUpDraft(questionID, followUpID)
					q.applyDetail(d)
					q.selectFollowUpByID(followUpID)
				}
			}
			if strings.TrimSpace(msg) != "" {
				q.app.setStatus(msg)
			} else {
				q.app.setStatus("追问回答已发布")
			}
		})
	}()
}

func (q *questionPage) updateItemFromDetail(d *clientQuestionDetail) {
	if d == nil {
		return
	}
	for i := range q.items {
		if q.items[i].ID != d.ID {
			continue
		}
		old := q.items[i]
		cur := clientQuestionListItem{
			ID:          d.ID,
			Content:     d.Content,
			IsAnswered:  d.IsAnswered,
			IsRead:      d.IsRead,
			IsPrivate:   d.IsPrivate,
			IsPinned:    d.IsPinned,
			ReportCount: d.ReportCount,
			CreatedAt:   d.CreatedAt,
		}
		q.items[i] = cur
		q.adjustStats(old, cur)
		q.model.setRows(q.items)
		if q.currentID == d.ID {
			q.selectRowForID(d.ID)
		}
		return
	}
}

func (q *questionPage) adjustStats(old, cur clientQuestionListItem) {
	if q.stats == nil {
		return
	}
	if old.IsAnswered != cur.IsAnswered {
		if cur.IsAnswered {
			q.stats.Answered++
			q.stats.Unanswered--
		} else {
			q.stats.Answered--
			q.stats.Unanswered++
		}
	}
	if old.IsRead != cur.IsRead {
		if cur.IsRead {
			q.stats.Read++
			q.stats.Unread--
		} else {
			q.stats.Read--
			q.stats.Unread++
		}
	}
	if old.IsPrivate != cur.IsPrivate {
		if cur.IsPrivate {
			q.stats.Private++
		} else {
			q.stats.Private--
		}
	}
	if old.IsPinned != cur.IsPinned {
		if cur.IsPinned {
			q.stats.Pinned++
		} else {
			q.stats.Pinned--
		}
	}
	q.updateStatsLabel()
}

func (q *questionPage) removeItem(id uint) {
	for i := range q.items {
		if q.items[i].ID != id {
			continue
		}
		old := q.items[i]
		if q.stats != nil {
			q.stats.Total--
			if old.IsAnswered {
				q.stats.Answered--
			} else {
				q.stats.Unanswered--
			}
			if old.IsRead {
				q.stats.Read--
			} else {
				q.stats.Unread--
			}
			if old.IsPrivate {
				q.stats.Private--
			}
			if old.IsPinned {
				q.stats.Pinned--
			}
			q.updateStatsLabel()
		}
		q.items = append(q.items[:i], q.items[i+1:]...)
		q.model.setRows(q.items)
		return
	}
}

func (q *questionPage) doAsync(label string, fn func(ctx context.Context) (string, error), done func(msg string)) {
	if q.detail == nil || q.currentID == 0 {
		showMessageBox(appTitle, "请先选择一条提问。")
		return
	}
	q.app.setStatus(label + "…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		msg, err := fn(ctx)
		q.app.runOnUI(func() {
			if q.app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					q.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, label+"失败："+err.Error())
				q.app.setStatus(label + "失败")
				return
			}
			if done != nil {
				done(msg)
			}
		})
	}()
}

func (q *questionPage) markRead() {
	id := q.currentID
	q.doAsync("标记已读", func(ctx context.Context) (string, error) {
		return "", q.app.api.QuestionSetRead(ctx, id)
	}, func(string) {
		if q.detail != nil && q.detail.ID == id {
			q.detail.IsRead = true
			q.refreshDetailFlags()
			q.updateItemFromDetail(q.detail)
		}
		q.app.setStatus("已标记为已读")
	})
}

func (q *questionPage) markReadLocally(id uint) {
	changed := false
	for i := range q.items {
		if q.items[i].ID != id || q.items[i].IsRead {
			continue
		}
		old := q.items[i]
		q.items[i].IsRead = true
		if q.stats != nil {
			q.adjustStats(old, q.items[i])
		} else {
			q.updateStatsLabel()
		}
		changed = true
	}
	if changed {
		q.model.setRows(q.items)
	}
	if q.detail != nil && q.detail.ID == id {
		q.detail.IsRead = true
		q.refreshDetailFlags()
	}
}

func (q *questionPage) markUnread() {
	id := q.currentID
	q.doAsync("标记未读", func(ctx context.Context) (string, error) {
		return "", q.app.api.QuestionSetUnread(ctx, id)
	}, func(string) {
		if q.detail != nil && q.detail.ID == id {
			q.detail.IsRead = false
			q.refreshDetailFlags()
			q.updateItemFromDetail(q.detail)
		}
		q.app.setStatus("已标记为未读")
	})
}

func (q *questionPage) togglePin() {
	id := q.currentID
	q.doAsync("切换置顶", func(ctx context.Context) (string, error) {
		pinned, err := q.app.api.QuestionTogglePin(ctx, id)
		if err != nil {
			return "", err
		}
		if pinned {
			return "1", nil
		}
		return "0", nil
	}, func(msg string) {
		pinned := msg == "1"
		if q.detail != nil && q.detail.ID == id {
			q.detail.IsPinned = pinned
			q.refreshDetailFlags()
			q.updateItemFromDetail(q.detail)
		}
		if pinned {
			q.app.setStatus("已置顶提问")
		} else {
			q.app.setStatus("已取消置顶")
		}
	})
}

func (q *questionPage) togglePrivate() {
	if q.detail == nil {
		showMessageBox(appTitle, "请先选择一条提问。")
		return
	}
	id := q.currentID
	wantPrivate := !q.detail.IsPrivate
	label := "设为私密"
	if !wantPrivate {
		label = "设为公开"
	}
	q.doAsync(label, func(ctx context.Context) (string, error) {
		if wantPrivate {
			return "", q.app.api.QuestionSetPrivate(ctx, id)
		}
		return "", q.app.api.QuestionSetPublic(ctx, id)
	}, func(string) {
		if q.detail != nil && q.detail.ID == id {
			q.detail.IsPrivate = wantPrivate
			q.refreshDetailFlags()
			q.updateItemFromDetail(q.detail)
		}
		q.app.setStatus(label + "成功")
	})
}

func (q *questionPage) nextUnread() {
	id := q.currentID
	q.doAsync("跳到下一未读", func(ctx context.Context) (string, error) {
		next, err := q.app.api.QuestionNextUnread(ctx, id)
		if err != nil {
			return "", err
		}
		if next == 0 {
			return "0", nil
		}
		return strconv.FormatUint(uint64(next), 10), nil
	}, func(msg string) {
		if q.detail != nil && q.detail.ID == id {
			q.detail.IsRead = true
			q.refreshDetailFlags()
			q.updateItemFromDetail(q.detail)
		}
		next64, _ := strconv.ParseUint(msg, 10, 64)
		if next64 == 0 {
			q.app.setStatus("没有未读提问")
			return
		}
		next := uint(next64)
		q.openQuestionNow(next)
		q.app.setStatus(fmt.Sprintf("已切换到下一未读提问 #%d", next))
	})
}

func (q *questionPage) deleteQuestion() {
	if q.detail == nil || q.currentID == 0 {
		showMessageBox(appTitle, "请先选择一条提问。")
		return
	}
	if !confirmMessageBox(appTitle, "确定要删除这条提问吗？此操作不可恢复。") {
		return
	}
	id := q.currentID
	q.doAsync("删除提问", func(ctx context.Context) (string, error) {
		return "", q.app.api.QuestionDelete(ctx, id)
	}, func(string) {
		q.removeItem(id)
		if q.currentID == id {
			q.clearDetail("请选择一条提问查看详情")
		}
		q.app.setStatus("提问已删除")
	})
}
