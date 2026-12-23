//go:build windows

package main

import (
	"context"
	"encoding/json"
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

type featureListModel struct {
	walk.TableModelBase
	rows []clientFeatureSettings
	list *uiList
}

func (m *featureListModel) RowCount() int { return len(m.rows) }

func (m *featureListModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	f := m.rows[row]
	switch col {
	case 0:
		return featureNameText(f.Key)
	case 1:
		if f.Enabled {
			return "开启"
		}
		return "关闭"
	case 2:
		if f.Open {
			return "可用"
		}
		if f.Reason != "" {
			return featureReasonText(f.Reason)
		}
		return "不可用"
	case 3:
		return fmt.Sprintf("%d/%d", f.QuotaCount, f.QuotaLimit)
	case 4:
		return featureModeText(f.Mode)
	}
	return ""
}

func (m *featureListModel) setRows(rows []clientFeatureSettings) {
	m.rows = append([]clientFeatureSettings(nil), rows...)
	if m.list != nil {
		items := make([]uiListItem, 0, len(m.rows))
		for i, f := range m.rows {
			enabledChip := uiChip{"已关闭", uiChipNeutral}
			if f.Enabled {
				enabledChip = uiChip{"已开启", uiChipSuccess}
			}
			stateChip := uiChip{"可用", uiChipSuccess}
			if !f.Open {
				stateChip = uiChip{featureReasonText(f.Reason), uiChipWarn}
				if f.Reason == "disabled" {
					stateChip.Tone = uiChipNeutral
				}
			}
			items = append(items, uiListItem{
				Kicker:    fmt.Sprintf("%02d", i+1),
				Title:     featureNameText(f.Key),
				Trailing:  featureModeText(f.Mode),
				Emphasize: f.Enabled && f.Open,
				Chips: []uiChip{
					enabledChip,
					stateChip,
					{Text: fmt.Sprintf("收集 %d / %d", f.QuotaCount, f.QuotaLimit), Tone: uiChipNeutral},
				},
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

func featureNameText(key string) string {
	switch key {
	case "question":
		return "提问"
	case "chat":
		return "私聊"
	case "vote":
		return "投票"
	default:
		return key
	}
}

func featureReasonText(reason string) string {
	switch reason {
	case "disabled":
		return "手动关闭"
	case "not_started":
		return "未到开放时间"
	case "ended":
		return "已过关闭时间"
	case "quota_reached":
		return "已达上限"
	default:
		return reason
	}
}

func featureModeText(mode string) string {
	switch mode {
	case "always":
		return "长期开放"
	case "window":
		return "定时窗口"
	case "recurring":
		return "每周循环"
	default:
		return mode
	}
}

type clientKeyTableModel struct {
	walk.TableModelBase
	rows []clientKeyItem
	list *uiList
}

func (m *clientKeyTableModel) RowCount() int { return len(m.rows) }

func (m *clientKeyTableModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	k := m.rows[row]
	switch col {
	case 0:
		return fmt.Sprintf("#%d", k.ID)
	case 1:
		if strings.TrimSpace(k.DeviceName) == "" {
			return "未命名设备"
		}
		return k.DeviceName
	case 2:
		return k.CreatedAt.Local().Format("2006-01-02")
	case 3:
		return k.ExpiresAt.Local().Format("2006-01-02")
	case 4:
		if k.LastUsedAt != nil {
			return k.LastUsedAt.Local().Format("01-02 15:04")
		}
		return "—"
	case 5:
		return k.LastUsedIP
	}
	return ""
}

func (m *clientKeyTableModel) setRows(rows []clientKeyItem) {
	m.rows = append([]clientKeyItem(nil), rows...)
	if m.list != nil {
		items := make([]uiListItem, 0, len(m.rows))
		for _, k := range m.rows {
			name := strings.TrimSpace(k.DeviceName)
			if name == "" {
				name = "未命名设备"
			}
			parts := []string{"签发 " + k.CreatedAt.Local().Format("2006-01-02"), "到期 " + k.ExpiresAt.Local().Format("2006-01-02")}
			if k.LastUsedAt != nil {
				parts = append(parts, "最近使用 "+uiRelativeShortTime(*k.LastUsedAt))
			} else {
				parts = append(parts, "尚未使用")
			}
			if strings.TrimSpace(k.LastUsedIP) != "" {
				parts = append(parts, "IP "+k.LastUsedIP)
			}
			items = append(items, uiListItem{
				Kicker:   fmt.Sprintf("#%d", k.ID),
				Title:    name,
				Subtitle: strings.Join(parts, "  ·  "),
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

type settingsPage struct {
	app  *mainApp
	root *walk.Composite

	nav          *uiNav
	sectionHost  *walk.Composite
	accountRoot  *walk.Composite
	featureRoot  *walk.Composite
	securityRoot *walk.Composite
	deviceRoot   *walk.Composite
	backupRoot   *walk.Composite

	// 账号
	nameEdit       *walk.LineEdit
	introEdit      *walk.LineEdit
	languageCombo  *walk.ComboBox
	notifyCheck    *walk.CheckBox
	telegramEdit   *walk.LineEdit
	themeCombo     *walk.ComboBox
	saveProfileBtn *walk.PushButton
	chatMaxEdit    *walk.LineEdit
	chatDailyEdit  *walk.LineEdit
	saveChatBtn    *walk.PushButton
	oldPwdEdit     *walk.LineEdit
	newPwdEdit     *walk.LineEdit
	pwdCodeEdit    *walk.LineEdit
	changePwdBtn   *walk.PushButton
	accountStatus  *walk.Label

	// 功能
	featureTable      *uiList
	featureModel      featureListModel
	featEnabled       *walk.CheckBox
	featMode          *walk.ComboBox
	featOpenAt        *walk.DateEdit
	featCloseAt       *walk.DateEdit
	featDays          [7]*walk.CheckBox
	featStart         *walk.DateEdit
	featEnd           *walk.DateEdit
	featWindowRow     *walk.Composite
	featRecurringRow  *walk.Composite
	featWindowPreset  *walk.PushButton
	featWorkdayPreset *walk.PushButton
	featHint          *walk.Label
	featQuota         *walk.LineEdit
	saveFeatBtn       *walk.PushButton
	resetQuotaBtn     *walk.PushButton
	featStatus        *walk.Label

	// 安全
	pagePwdEdit    *walk.LineEdit
	askPwdEdit     *walk.LineEdit
	pagePwdStatus  *walk.Label
	askPwdStatus   *walk.Label
	harassCheck    *uiSwitch
	blockWordsEdit *walk.TextEdit
	strictSeg      *uiSegmented
	tagsEdit       *walk.LineEdit
	showHomeCheck  *uiSwitch
	securityStatus *walk.Label

	// 设备与两步验证
	keyTable          *uiList
	keyModel          clientKeyTableModel
	keyStatus         *walk.Label
	revokeKeyBtn      *walk.PushButton
	revokeAllBtn      *walk.PushButton
	createKeyBtn      *walk.PushButton
	totpStatus        *walk.Label
	totpQRBox         *walk.Composite
	totpQRView        *walk.ImageView
	totpManualBtn     *walk.PushButton
	totpPendingSecret string
	totpPendingURI    string
	totpSecretView    *walk.TextEdit
	totpCodeEdit      *walk.LineEdit
	totpSetupBtn      *walk.PushButton
	totpEnableBtn     *walk.PushButton
	totpDisableBtn    *walk.PushButton
	totpRegenBtn      *walk.PushButton
	deactivateBtn     *walk.PushButton
	backupBtn         *walk.PushButton
	backupStatus      *walk.Label

	settings *clientSettings
	keys     *clientKeysResponse
	loaded   bool
	loading  bool
	featSeq  int
	keySeq   int
}

func (s *settingsPage) page() declarative.Composite {
	if s.nav == nil {
		s.nav = newUINav([]string{"账号", "功能管理", "内容防护", "设备与两步验证", "数据与备份"}, false, 40, func(i int) {
			s.switchSection(i)
		})
	}
	return declarative.Composite{
		AssignTo:   &s.root,
		Visible:    false,
		Background: uiThemeBgBrush(),
		Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout:        declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
				StretchFactor: 1,
				Children: []declarative.Widget{
					declarative.Composite{
						MinSize:    declarative.Size{Width: 164},
						MaxSize:    declarative.Size{Width: 164},
						Background: uiThemeBgBrush(),
						Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
						Children: []declarative.Widget{
							s.nav.widget(),
						},
					},
					declarative.Composite{
						AssignTo:      &s.sectionHost,
						StretchFactor: 1000,
						MaxSize:       declarative.Size{Width: 100000},
						Background:    uiThemeSurfaceBrush(),
						Layout:        declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
						Children: []declarative.Widget{
							s.accountTab(),
							s.featureTab(),
							s.securityTab(),
							s.deviceTab(),
							s.backupTab(),
						},
					},
				},
			},
		},
	}
}

func (s *settingsPage) switchSection(index int) {
	if index < 0 || index > 4 {
		return
	}
	roots := []*walk.Composite{s.accountRoot, s.featureRoot, s.securityRoot, s.deviceRoot, s.backupRoot}
	// 与主导航切换同理：先全部收起再显示目标分区，避免两个分区同时可见
	// 导致 walk 把最小高度叠加后把窗口撑高。
	if s.app != nil && s.app.win != nil {
		s.app.win.SetSuspended(true)
	}
	for _, r := range roots {
		if r != nil {
			r.SetVisible(false)
		}
	}
	if roots[index] != nil {
		roots[index].SetVisible(true)
	}
	if s.app != nil && s.app.win != nil {
		s.app.win.SetSuspended(false)
	}
	if s.nav != nil {
		s.nav.SetActive(index)
	}
}

func (s *settingsPage) accountTab() declarative.Composite {
	return declarative.Composite{
		AssignTo:   &s.accountRoot,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 26, Top: 16, Right: 28, Bottom: 16},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "个人资料", Font: uiSectionFont},
					declarative.HSpacer{},
					declarative.CheckBox{AssignTo: &s.notifyCheck, Text: "接收邮件通知"},
					declarative.PushButton{AssignTo: &s.saveProfileBtn, Text: "保存资料", MinSize: declarative.Size{Width: 90, Height: 32}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						StretchFactor: 3,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "昵称", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.nameEdit, MinSize: declarative.Size{Height: 32}},
						},
					},
					declarative.Composite{
						StretchFactor: 2,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "界面语言", Font: uiSmallFont},
							declarative.ComboBox{AssignTo: &s.languageCombo, Model: []string{"简体中文", "繁體中文", "English", "日本語"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 160, Height: 32}},
						},
					},
				},
			},
			declarative.Composite{
				Layout: declarative.VBox{MarginsZero: true, Spacing: 4},
				Children: []declarative.Widget{
					declarative.Label{Text: "介绍", Font: uiSmallFont},
					declarative.LineEdit{AssignTo: &s.introEdit, MinSize: declarative.Size{Height: 32}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						StretchFactor: 3,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "Telegram Chat ID", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.telegramEdit, MinSize: declarative.Size{Height: 32}},
						},
					},
					declarative.Composite{
						StretchFactor: 2,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "站点主题", Font: uiSmallFont},
							declarative.ComboBox{AssignTo: &s.themeCombo, Model: []string{"跟随站点默认"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 180, Height: 32}},
						},
					},
				},
			},
			declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "私聊设置", Font: uiSectionFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &s.saveChatBtn, Text: "保存私聊设置", MinSize: declarative.Size{Height: 32}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						Layout: declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "单会话消息上限", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.chatMaxEdit, MinSize: declarative.Size{Width: 110, Height: 32}},
						},
					},
					declarative.Composite{
						Layout: declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "每日消息上限（0 = 不限）", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.chatDailyEdit, MinSize: declarative.Size{Width: 110, Height: 32}},
						},
					},
					declarative.HSpacer{},
				},
			},
			declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "修改密码", Font: uiSectionFont},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &s.changePwdBtn, Text: "修改密码", MinSize: declarative.Size{Height: 32}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						StretchFactor: 1,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "当前密码", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.oldPwdEdit, PasswordMode: true, MinSize: declarative.Size{Height: 32}},
						},
					},
					declarative.Composite{
						StretchFactor: 1,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "新密码", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.newPwdEdit, PasswordMode: true, MinSize: declarative.Size{Height: 32}},
						},
					},
					declarative.Composite{
						StretchFactor: 1,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "动态码（开启两步验证时）", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &s.pwdCodeEdit, MinSize: declarative.Size{Height: 32}},
						},
					},
				},
			},
			declarative.Label{AssignTo: &s.accountStatus, Text: "修改密码后当前设备密钥会立即失效，需要重新登录。", Font: uiSmallFont, StretchFactor: 1},
			declarative.VSpacer{StretchFactor: 1000},
		},
	}
}

func (s *settingsPage) featureTab() declarative.Composite {
	if s.featureTable == nil {
		s.featureTable = newUIList(68, "暂无功能数据")
		s.featureModel.list = s.featureTable
	}
	featureWidget := s.featureTable.widget()
	featureWidget.StretchFactor = 0
	featureWidget.MinSize = declarative.Size{Height: 220}
	featureWidget.MaxSize = declarative.Size{Height: 230}
	return declarative.Composite{
		AssignTo:   &s.featureRoot,
		Visible:    false,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 26, Top: 16, Right: 28, Bottom: 16},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			featureWidget,
			declarative.Composite{
				Layout: declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{Text: "编辑选中功能", Font: uiSectionFont},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.CheckBox{AssignTo: &s.featEnabled, Text: "开启该功能"},
							declarative.Label{Text: "收集模式"},
							declarative.ComboBox{AssignTo: &s.featMode, Model: []string{"长期开放", "定时窗口", "每周循环"}, CurrentIndex: 0, MinSize: declarative.Size{Width: 112}},
							declarative.Label{Text: "收集上限（0=不限）"},
							declarative.LineEdit{AssignTo: &s.featQuota, MinSize: declarative.Size{Width: 80}},
						},
					},
					declarative.Composite{
						AssignTo: &s.featWindowRow,
						Visible:  false,
						Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.Label{Text: "开放时间"},
							declarative.DateEdit{AssignTo: &s.featOpenAt, Format: "yyyy-MM-dd HH:mm", MinSize: declarative.Size{Width: 188}},
							declarative.Label{Text: "关闭时间"},
							declarative.DateEdit{AssignTo: &s.featCloseAt, Format: "yyyy-MM-dd HH:mm", MinSize: declarative.Size{Width: 188}},
							declarative.PushButton{AssignTo: &s.featWindowPreset, Text: "现在起 24 小时", MinSize: declarative.Size{Height: 30}},
						},
					},
					declarative.Composite{
						AssignTo: &s.featRecurringRow,
						Visible:  false,
						Layout:   declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 5},
						Children: []declarative.Widget{
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 4},
								Children: []declarative.Widget{
									declarative.Label{Text: "开放日（不勾选=每天）"},
									declarative.CheckBox{AssignTo: &s.featDays[0], Text: "周日"},
									declarative.CheckBox{AssignTo: &s.featDays[1], Text: "周一"},
									declarative.CheckBox{AssignTo: &s.featDays[2], Text: "周二"},
									declarative.CheckBox{AssignTo: &s.featDays[3], Text: "周三"},
									declarative.CheckBox{AssignTo: &s.featDays[4], Text: "周四"},
									declarative.CheckBox{AssignTo: &s.featDays[5], Text: "周五"},
									declarative.CheckBox{AssignTo: &s.featDays[6], Text: "周六"},
									declarative.PushButton{AssignTo: &s.featWorkdayPreset, Text: "工作日晚上", MinSize: declarative.Size{Height: 30}},
								},
							},
							declarative.Composite{
								Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
								Children: []declarative.Widget{
									declarative.Label{Text: "开始时间"},
									declarative.DateEdit{AssignTo: &s.featStart, Format: "HH:mm", MinSize: declarative.Size{Width: 92}},
									declarative.Label{Text: "结束时间"},
									declarative.DateEdit{AssignTo: &s.featEnd, Format: "HH:mm", MinSize: declarative.Size{Width: 92}},
									declarative.Label{Text: "结束须晚于开始，跨午夜请用两个时段或定时窗口", Font: uiSmallFont},
								},
							},
						},
					},
					declarative.Label{AssignTo: &s.featHint, Text: "", Font: uiSmallFont},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.PushButton{AssignTo: &s.saveFeatBtn, Text: "保存功能设置"},
							declarative.PushButton{AssignTo: &s.resetQuotaBtn, Text: "重置收集计数"},
							declarative.HSpacer{},
							declarative.Label{AssignTo: &s.featStatus, Text: ""},
						},
					},
				},
			},
			newUIFillSpacer(uiColSurface).widget(),
		},
	}
}

func (s *settingsPage) backupTab() declarative.Composite {
	return declarative.Composite{
		AssignTo:   &s.backupRoot,
		Visible:    false,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 26, Top: 16, Right: 28, Bottom: 16},
			Spacing:   10,
		},
		Children: []declarative.Widget{
			declarative.Label{Text: "本地导出 / 备份", Font: uiSectionFont},
			declarative.Label{Text: "将当前站点的全部提问、追问回答、私聊消息、投票详情及结果 CSV、设置与洞察快照导出为一个 JSON 文件，便于离线归档。", Font: uiSmallFont},
			declarative.Label{Text: "备份会按页读取全部列表并逐条拉取详情，数据多时需要一点时间；期间可以继续使用其他页面。", Font: uiSmallFont},
			declarative.Label{Text: "文件不包含客户端设备密钥、登录密码或两步验证密钥；但包含提问和私聊原文，请只保存在可信位置。", Font: uiSmallFont},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &s.backupBtn, Text: "导出本地备份…", MinSize: declarative.Size{Width: 136, Height: 34}},
					declarative.Label{AssignTo: &s.backupStatus, Text: "尚未导出", Font: uiSmallFont},
					declarative.HSpacer{},
				},
			},
			declarative.VSpacer{StretchFactor: 1000},
		},
	}
}

// settingsCard 把一组设置放进带细描边的白底卡片，统一设置页的分组与留白。
func settingsCard(title, description string, rows ...declarative.Widget) declarative.Widget {
	children := make([]declarative.Widget, 0, len(rows)+2)
	header := make([]declarative.Widget, 0, 3)
	if title != "" {
		header = append(header, declarative.Label{Text: title, Font: uiSectionFont, TextColor: uiColText})
	}
	if description != "" {
		header = append(header, declarative.Label{Text: description, Font: uiSmallFont, TextColor: uiColMuted})
	}
	if len(header) > 0 {
		header = append(header, declarative.HSpacer{})
		children = append(children, declarative.Composite{
			Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
			Children: header,
		})
	}
	children = append(children, rows...)
	return declarative.Composite{
		Background: declarative.SolidColorBrush{Color: uiColBorder},
		Layout: declarative.VBox{
			Alignment:   declarative.AlignHNearVNear,
			Margins:     declarative.Margins{Left: 1, Top: 1, Right: 1, Bottom: 1},
			SpacingZero: true,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Background: uiThemeSurfaceBrush(),
				Layout: declarative.VBox{
					Alignment: declarative.AlignHNearVNear,
					Margins:   declarative.Margins{Left: 18, Top: 10, Right: 18, Bottom: 10},
					Spacing:   6,
				},
				Children: children,
			},
		},
	}
}

// settingsSwitchWidget 把开关放进一个垂直居中的固定宽度容器里：
// 同一行有更高的输入框时，开关仍保持 44×24 的尺寸，不会被拉高。
func settingsSwitchWidget(sw *uiSwitch) declarative.Widget {
	return declarative.Composite{
		MaxSize: declarative.Size{Width: 44},
		Layout:  declarative.VBox{Alignment: declarative.AlignHCenterVCenter, MarginsZero: true, SpacingZero: true},
		Children: []declarative.Widget{
			sw.widget(),
		},
	}
}

// securityTab 把内容防护做成居中的单列设置面板：宽屏上也不会被拉成一片散开的表单。
func (s *settingsPage) securityTab() declarative.Composite {
	content := s.securityTabContent()
	content.AssignTo = nil
	content.Visible = nil
	content.MaxSize = declarative.Size{Width: 860}
	return declarative.Composite{
		AssignTo:   &s.securityRoot,
		Visible:    false,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment:   declarative.AlignHNearVNear,
			MarginsZero: true,
			SpacingZero: true,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout: declarative.HBox{
					Alignment:   declarative.AlignHNearVNear,
					MarginsZero: true,
					SpacingZero: true,
				},
				StretchFactor: 1,
				Children: []declarative.Widget{
					declarative.HSpacer{},
					content,
					declarative.HSpacer{},
				},
			},
			declarative.VSpacer{StretchFactor: 1000},
		},
	}
}

func (s *settingsPage) securityTabContent() declarative.Composite {
	if s.harassCheck == nil {
		s.harassCheck = newUISwitch(false, func(bool) { s.saveHarassment() })
	}
	if s.showHomeCheck == nil {
		s.showHomeCheck = newUISwitch(false, nil)
	}
	if s.strictSeg == nil {
		s.strictSeg = newUISegmented([]string{"宽松", "标准", "严格"}, 1, func(int) { s.saveStrictness() })
	}
	return declarative.Composite{
		AssignTo:   &s.securityRoot,
		Visible:    false,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 26, Top: 12, Right: 26, Bottom: 12},
			Spacing:   10,
		},
		Children: []declarative.Widget{
			settingsCard("访问密码", "分别保护提问箱页面和提问入口，留空并更新即可关闭",
				declarative.Composite{
					Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
					Children: []declarative.Widget{
						declarative.Label{AssignTo: &s.pagePwdStatus, Text: "页面访问密码：未设置", MinSize: declarative.Size{Width: 168}},
						declarative.LineEdit{AssignTo: &s.pagePwdEdit, PasswordMode: true, CueBanner: "新密码（6-30 位，留空关闭）", MinSize: declarative.Size{Width: 280, Height: 32}},
						declarative.PushButton{Text: "更新页面密码", OnClicked: s.savePagePassword, MinSize: declarative.Size{Width: 120, Height: 32}},
						declarative.HSpacer{},
					},
				},
				declarative.Composite{
					Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
					Children: []declarative.Widget{
						declarative.Label{AssignTo: &s.askPwdStatus, Text: "提问密码：未设置", MinSize: declarative.Size{Width: 168}},
						declarative.LineEdit{AssignTo: &s.askPwdEdit, PasswordMode: true, CueBanner: "新密码（6-30 位，留空关闭）", MinSize: declarative.Size{Width: 280, Height: 32}},
						declarative.PushButton{Text: "更新提问密码", OnClicked: s.saveAskPassword, MinSize: declarative.Size{Width: 120, Height: 32}},
						declarative.HSpacer{},
					},
				},
			),
			settingsCard("防骚扰与审核", "修改后立即生效",
				declarative.Composite{
					MaxSize: declarative.Size{Height: 28},
					Layout:  declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
					Children: []declarative.Widget{
						settingsSwitchWidget(s.harassCheck),
						declarative.Label{Text: "仅允许注册用户向我提问", Font: uiFont},
						declarative.Label{Text: "关闭后，匿名访客也可以提交提问。", Font: uiSmallFont, TextColor: uiColMuted},
						declarative.HSpacer{},
					},
				},
				declarative.Composite{
					MaxSize: declarative.Size{Height: 34},
					Layout:  declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
					Children: []declarative.Widget{
						declarative.Label{Text: "审核严格度", Font: uiFont},
						s.strictSeg.widget(),
						declarative.HSpacer{},
					},
				},
			),
			settingsCard("全局屏蔽词", "多个词用逗号分隔，命中后拦截",
				declarative.TextEdit{AssignTo: &s.blockWordsEdit, VScroll: true, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 64}, MaxSize: declarative.Size{Height: 64}},
				declarative.Composite{
					Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
					Children: []declarative.Widget{
						declarative.PushButton{Text: "保存屏蔽词", OnClicked: s.saveBlockWords, MinSize: declarative.Size{Height: 32}},
						declarative.HSpacer{},
					},
				},
			),
			settingsCard("标签", "逗号分隔多个标签，可设置是否在首页展示",
				declarative.Composite{
					MaxSize: declarative.Size{Height: 34},
					Layout:  declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
					Children: []declarative.Widget{
						declarative.LineEdit{AssignTo: &s.tagsEdit, StretchFactor: 1, MinSize: declarative.Size{Width: 280, Height: 32}, MaxSize: declarative.Size{Width: 480, Height: 32}},
						settingsSwitchWidget(s.showHomeCheck),
						declarative.Label{Text: "在首页展示", Font: uiFont},
						declarative.HSpacer{},
						declarative.PushButton{Text: "保存标签", OnClicked: s.saveTags, MinSize: declarative.Size{Width: 88, Height: 32}},
					},
				},
			),
			declarative.Label{AssignTo: &s.securityStatus, Text: "", Font: uiSmallFont},
			newUIFillSpacer(uiColSurface).widget(),
		},
	}
}

func (s *settingsPage) deviceTab() declarative.Composite {
	if s.keyTable == nil {
		s.keyTable = newUIList(64, "还没有已授权设备")
		s.keyModel.list = s.keyTable
	}
	keyWidget := s.keyTable.widget()
	keyWidget.StretchFactor = 0
	keyWidget.MinSize = declarative.Size{Height: 150}
	keyWidget.MaxSize = declarative.Size{Height: 154}
	return declarative.Composite{
		AssignTo:   &s.deviceRoot,
		Visible:    false,
		Background: uiThemeSurfaceBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 26, Top: 16, Right: 28, Bottom: 16},
			Spacing:   8,
		},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout: declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
				Children: []declarative.Widget{
					declarative.Label{Text: "已授权设备密钥", Font: uiSectionFont},
					keyWidget,
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.PushButton{AssignTo: &s.revokeKeyBtn, Text: "撤销选中设备", MinSize: declarative.Size{Width: 112, Height: 30}},
							declarative.PushButton{AssignTo: &s.revokeAllBtn, Text: "撤销全部设备…", MinSize: declarative.Size{Width: 150, Height: 30}},
							declarative.PushButton{AssignTo: &s.createKeyBtn, Text: "导出新密钥…", MinSize: declarative.Size{Width: 116, Height: 30}},
							declarative.HSpacer{},
							declarative.Label{AssignTo: &s.keyStatus, Text: ""},
						},
					},
				},
			},
			declarative.Composite{
				Layout: declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
				Children: []declarative.Widget{
					declarative.Label{Text: "两步验证（TOTP）", Font: uiSectionFont},
					declarative.Label{AssignTo: &s.totpStatus, Text: "未开启"},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.PushButton{AssignTo: &s.totpSetupBtn, Text: "生成绑定密钥"},
							declarative.Label{Text: "动态码"},
							declarative.LineEdit{AssignTo: &s.totpCodeEdit, MinSize: declarative.Size{Width: 80}},
							declarative.PushButton{AssignTo: &s.totpEnableBtn, Text: "确认开启"},
							declarative.PushButton{AssignTo: &s.totpDisableBtn, Text: "关闭两步验证"},
							declarative.PushButton{AssignTo: &s.totpRegenBtn, Text: "重新生成恢复码…"},
						},
					},
					declarative.Composite{
						AssignTo: &s.totpQRBox,
						Visible:  false,
						Layout:   declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
						Children: []declarative.Widget{
							declarative.Composite{
								MinSize:    declarative.Size{Width: 136, Height: 136},
								MaxSize:    declarative.Size{Width: 136, Height: 136},
								Background: declarative.SolidColorBrush{Color: uiColBorder},
								Layout:     declarative.VBox{Margins: declarative.Margins{Left: 1, Top: 1, Right: 1, Bottom: 1}, SpacingZero: true},
								Children: []declarative.Widget{
									declarative.ImageView{
										AssignTo: &s.totpQRView,
										MinSize:  declarative.Size{Width: 134, Height: 134},
										MaxSize:  declarative.Size{Width: 134, Height: 134},
										Mode:     declarative.ImageViewModeShrink,
									},
								},
							},
							declarative.Composite{
								Layout: declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
								Children: []declarative.Widget{
									declarative.Label{
										Text:          "用 Microsoft Authenticator、Google Authenticator 或支持 TOTP 的密码管理器扫描二维码。\n\n无法扫码时，可复制手动密钥与链接后粘贴到验证器。\n二维码仅用于本次绑定，请勿分享给他人。",
										Font:          uiSmallFont,
										StretchFactor: 1,
									},
									declarative.PushButton{AssignTo: &s.totpManualBtn, Text: "复制密钥与链接", MinSize: declarative.Size{Width: 132, Height: 30}},
								},
							},
						},
					},
					declarative.TextEdit{AssignTo: &s.totpSecretView, ReadOnly: true, VScroll: true, Background: uiThemeSurfaceBrush(), TextColor: uiColText, MinSize: declarative.Size{Height: 48}, MaxSize: declarative.Size{Height: 48}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &s.deactivateBtn, Text: "停用账号并清空数据…", MinSize: declarative.Size{Width: 166, Height: 30}},
					declarative.HSpacer{},
					declarative.Label{Text: "停用不可恢复，需要当前密码；开启两步验证时还需动态码。"},
				},
			},
			newUIFillSpacer(uiColSurface).widget(),
		},
	}
}

func (s *settingsPage) bind() {
	s.saveProfileBtn.Clicked().Attach(s.saveProfile)
	s.saveChatBtn.Clicked().Attach(s.saveChat)
	s.changePwdBtn.Clicked().Attach(s.changePassword)
	s.featureTable.CurrentIndexChanged().Attach(s.onFeatureSelect)
	s.saveFeatBtn.Clicked().Attach(s.saveFeature)
	s.resetQuotaBtn.Clicked().Attach(s.resetFeatureQuota)
	s.featMode.CurrentIndexChanged().Attach(s.onFeatureModeChanged)
	s.featWindowPreset.Clicked().Attach(s.applyWindow24hPreset)
	s.featWorkdayPreset.Clicked().Attach(s.applyWorkdayEveningPreset)
	for i := range s.featDays {
		if cb := s.featDays[i]; cb != nil {
			cb.Clicked().Attach(s.updateFeatureScheduleHint)
		}
	}
	for _, de := range []*walk.DateEdit{s.featOpenAt, s.featCloseAt, s.featStart, s.featEnd} {
		if de != nil {
			de.DateChanged().Attach(s.updateFeatureScheduleHint)
		}
	}
	s.backupBtn.Clicked().Attach(s.exportLocalBackup)
	s.revokeKeyBtn.Clicked().Attach(s.revokeSelectedKey)
	s.revokeAllBtn.Clicked().Attach(s.revokeAllKeys)
	s.keyTable.CurrentIndexChanged().Attach(func() {
		idx := s.keyTable.CurrentIndex()
		s.revokeKeyBtn.SetEnabled(idx >= 0 && idx < len(s.keyModel.rows))
	})
	s.createKeyBtn.Clicked().Attach(s.createKey)
	s.totpSetupBtn.Clicked().Attach(s.setupTOTP)
	s.totpManualBtn.Clicked().Attach(s.copyTOTPManual)
	s.totpEnableBtn.Clicked().Attach(s.enableTOTP)
	s.totpDisableBtn.Clicked().Attach(s.disableTOTP)
	s.totpRegenBtn.Clicked().Attach(s.regenerateTOTPCodes)
	s.deactivateBtn.Clicked().Attach(s.deactivateAccount)
	uiStyleButton(s.saveProfileBtn, uiButtonInk)
	uiStyleButton(s.saveChatBtn, uiButtonOutline)
	uiStyleButton(s.changePwdBtn, uiButtonOutline)
	uiStyleButton(s.saveFeatBtn, uiButtonInk)
	uiStyleButton(s.resetQuotaBtn, uiButtonOutline)
	uiStyleButton(s.featWindowPreset, uiButtonOutline)
	uiStyleButton(s.featWorkdayPreset, uiButtonOutline)
	uiStyleButton(s.backupBtn, uiButtonInk)
	uiStyleButton(s.revokeKeyBtn, uiButtonDanger)
	uiStyleButton(s.revokeAllBtn, uiButtonDanger)
	uiStyleButton(s.createKeyBtn, uiButtonOutline)
	uiStyleButton(s.totpSetupBtn, uiButtonOutline)
	uiStyleButton(s.totpManualBtn, uiButtonOutline)
	uiStyleButton(s.totpEnableBtn, uiButtonOutline)
	uiStyleButton(s.totpDisableBtn, uiButtonOutline)
	uiStyleButton(s.totpRegenBtn, uiButtonOutline)
	uiStyleButton(s.deactivateBtn, uiButtonDanger)
	uiColorLabel(s.accountStatus, uiColMuted)
	uiColorLabel(s.featStatus, uiColMuted)
	uiColorLabel(s.securityStatus, uiColMuted)
	uiColorLabel(s.keyStatus, uiColMuted)
	uiColorLabel(s.totpStatus, uiColMuted)
	uiColorLabel(s.backupStatus, uiColMuted)
	uiColorLabel(s.pagePwdStatus, uiColSecondary)
	uiColorLabel(s.askPwdStatus, uiColSecondary)
	s.setFeatureControlsEnabled(false)
	s.revokeKeyBtn.SetEnabled(false)
	s.totpRegenBtn.SetEnabled(false)
	s.switchSection(0)
}

func (s *settingsPage) ensureLoaded() {
	if !s.loaded {
		s.loadSettings()
		s.loadKeys()
	}
}

func (s *settingsPage) loadSettings() {
	if s.app == nil || s.app.closed.Load() {
		return
	}
	s.app.setStatus("正在加载账号设置…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		got, err := s.app.api.GetSettings(ctx)
		s.app.runOnUI(func() {
			if s.app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					s.app.handleKeyInvalid()
					return
				}
				_ = s.accountStatus.SetText("加载设置失败：" + err.Error())
				s.app.setStatus("加载账号设置失败")
				return
			}
			s.loaded = true
			s.settings = got
			s.applySettings()
			s.app.setStatus("账号设置已加载")
		})
	}()
}

func findLangIndex(lang string) int {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "zh-cn", "zh_cn", "zh":
		return 0
	case "zh-tw", "zh_tw":
		return 1
	case "en", "en-us", "en-gb":
		return 2
	case "ja", "ja-jp":
		return 3
	default:
		return 0
	}
}

func langValue(i int) string {
	switch i {
	case 0:
		return "zh-CN"
	case 1:
		return "zh-TW"
	case 2:
		return "en"
	case 3:
		return "ja"
	default:
		return "zh-CN"
	}
}

func (s *settingsPage) applySettings() {
	p := s.settings
	if p == nil {
		return
	}
	s.loading = true
	defer func() { s.loading = false }()
	_ = s.nameEdit.SetText(p.User.Name)
	_ = s.introEdit.SetText(p.Profile.Intro)
	s.languageCombo.SetCurrentIndex(findLangIndex(p.User.Language))
	s.notifyCheck.SetChecked(p.User.NotifyEmail)
	_ = s.telegramEdit.SetText(p.User.TelegramChatID)
	themes := []string{"跟随站点默认"}
	themeIdx := 0
	for i, t := range p.Themes {
		themes = append(themes, t.Name)
		if strings.EqualFold(t.Slug, p.Profile.Theme) {
			themeIdx = i + 1
		}
	}
	s.themeCombo.SetModel(themes)
	s.themeCombo.SetCurrentIndex(themeIdx)
	_ = s.chatMaxEdit.SetText(strconv.Itoa(p.User.ChatMaxMessages))
	_ = s.chatDailyEdit.SetText(strconv.Itoa(p.User.DailyMessageLimit))

	rows := make([]clientFeatureSettings, 0, 3)
	for _, key := range []string{"question", "chat", "vote"} {
		if f, ok := p.Features[key]; ok {
			rows = append(rows, f)
		}
	}
	s.featureModel.setRows(rows)
	if len(rows) > 0 {
		s.featureTable.SetCurrentIndex(0)
		s.applyFeatureEditor(rows[0])
	}

	if p.Security.HasPagePassword {
		_ = s.pagePwdStatus.SetText("页面访问密码：已设置")
	} else {
		_ = s.pagePwdStatus.SetText("页面访问密码：未设置")
	}
	if p.Security.HasAskPassword {
		_ = s.askPwdStatus.SetText("提问密码：已设置")
	} else {
		_ = s.askPwdStatus.SetText("提问密码：未设置")
	}
	_ = s.pagePwdEdit.SetText("")
	_ = s.askPwdEdit.SetText("")
	s.harassCheck.SetChecked(p.Security.HarassmentRegisterOnly)
	_ = s.blockWordsEdit.SetText(p.Security.BlockWords)
	strictIdx := 2
	switch p.Security.ModerationStrictness {
	case "lax":
		strictIdx = 0
	case "standard":
		strictIdx = 1
	case "strict":
		strictIdx = 2
	}
	if p.Security.StrictnessLocked {
		strictIdx = 2
	}
	s.strictSeg.SetCurrentIndex(strictIdx)
	if p.Security.StrictnessLocked {
		s.strictSeg.SetEnabled(false)
	} else {
		s.strictSeg.SetEnabled(true)
	}
	_ = s.tagsEdit.SetText(p.User.Tags)
	s.showHomeCheck.SetChecked(p.User.ShowInHome)
	// 刷新设置后旧的待绑定二维码不再代表当前页面状态；需要时由 setupTOTP 重新显示。
	s.clearTOTPQR()
	if p.Security.TOTPEnabled {
		_ = s.totpStatus.SetText("两步验证：已开启（恢复码剩余请以开启时显示为准）")
		s.totpSetupBtn.SetEnabled(false)
		s.totpEnableBtn.SetEnabled(false)
		s.totpDisableBtn.SetEnabled(true)
		s.totpRegenBtn.SetEnabled(true)
	} else if p.Security.TOTPPending {
		_ = s.totpStatus.SetText("两步验证：已生成待确认密钥，请输入验证器动态码并确认")
		s.totpSetupBtn.SetEnabled(true)
		s.totpEnableBtn.SetEnabled(true)
		s.totpDisableBtn.SetEnabled(false)
		s.totpRegenBtn.SetEnabled(false)
	} else {
		_ = s.totpStatus.SetText("两步验证：未开启")
		s.totpSetupBtn.SetEnabled(true)
		s.totpEnableBtn.SetEnabled(false)
		s.totpDisableBtn.SetEnabled(false)
		s.totpRegenBtn.SetEnabled(false)
	}
}

func (s *settingsPage) saveProfile() {
	if s.settings == nil {
		return
	}
	themes := s.settings.Themes
	themeSlug := ""
	if idx := s.themeCombo.CurrentIndex(); idx > 0 && idx <= len(themes) {
		themeSlug = themes[idx-1].Slug
	}
	payload := map[string]interface{}{
		"name":             strings.TrimSpace(s.nameEdit.Text()),
		"intro":            strings.TrimSpace(s.introEdit.Text()),
		"language":         langValue(s.languageCombo.CurrentIndex()),
		"notify_email":     s.notifyCheck.Checked(),
		"telegram_chat_id": strings.TrimSpace(s.telegramEdit.Text()),
	}
	if err := s.app.api.UpdateProfile(context.Background(), payload); err != nil {
		showMessageBox(appTitle, "保存资料失败："+err.Error())
		return
	}
	if themeSlug != s.settings.Profile.Theme {
		if err := s.app.api.UpdateTheme(context.Background(), themeSlug); err != nil {
			showMessageBox(appTitle, "保存主题失败："+err.Error())
			return
		}
	}
	s.loadSettings()
	s.app.loadProfile()
	_ = s.accountStatus.SetText("个人资料已保存")
}

func (s *settingsPage) saveChat() {
	maxN, err1 := strconv.Atoi(strings.TrimSpace(s.chatMaxEdit.Text()))
	dailyN, err2 := strconv.Atoi(strings.TrimSpace(s.chatDailyEdit.Text()))
	if err1 != nil || err2 != nil {
		showMessageBox(appTitle, "请输入有效的数字。")
		return
	}
	if err := s.app.api.UpdateChatSettings(context.Background(), maxN, dailyN); err != nil {
		showMessageBox(appTitle, "保存私聊设置失败："+err.Error())
		return
	}
	s.loadSettings()
	s.app.loadProfile()
	_ = s.accountStatus.SetText("私聊设置已保存")
}

func (s *settingsPage) changePassword() {
	oldPwd := s.oldPwdEdit.Text()
	newPwd := s.newPwdEdit.Text()
	if oldPwd == "" || newPwd == "" {
		showMessageBox(appTitle, "请填写当前密码与新密码。")
		return
	}
	if len(newPwd) < 8 {
		showMessageBox(appTitle, "新密码至少 8 位。")
		return
	}
	if !confirmMessageBox(appTitle, "修改密码后当前设备密钥会立即失效，需要重新登录。继续吗？") {
		return
	}
	s.changePwdBtn.SetEnabled(false)
	go func() {
		err := s.app.api.ChangePassword(context.Background(), oldPwd, newPwd, strings.TrimSpace(s.pwdCodeEdit.Text()))
		s.app.runOnUI(func() {
			if s.app.closed.Load() {
				return
			}
			s.changePwdBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					s.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "修改密码失败："+err.Error())
				return
			}
			_ = s.oldPwdEdit.SetText("")
			_ = s.newPwdEdit.SetText("")
			_ = s.pwdCodeEdit.SetText("")
			showMessageBox(appTitle, "密码已修改，请重新登录。")
			s.app.handleKeyInvalid()
		})
	}()
}

func (s *settingsPage) onFeatureSelect() {
	if s.loading {
		return
	}
	idx := s.featureTable.CurrentIndex()
	if idx < 0 || idx >= len(s.featureModel.rows) {
		s.setFeatureControlsEnabled(false)
		return
	}
	s.applyFeatureEditor(s.featureModel.rows[idx])
}

func (s *settingsPage) applyFeatureEditor(f clientFeatureSettings) {
	s.loading = true
	defer func() { s.loading = false }()
	s.featSeq = 0
	if f.Key == "" {
		s.setFeatureControlsEnabled(false)
		return
	}
	s.featEnabled.SetChecked(f.Enabled)
	modeIdx := 0
	switch f.Mode {
	case "window":
		modeIdx = 1
	case "recurring":
		modeIdx = 2
	}
	s.featMode.SetCurrentIndex(modeIdx)
	now := time.Now().Truncate(time.Minute)
	openAt := now
	if f.OpenAt != nil && !f.OpenAt.IsZero() {
		openAt = f.OpenAt.Local()
	}
	closeAt := now.Add(24 * time.Hour)
	if f.CloseAt != nil && !f.CloseAt.IsZero() {
		closeAt = f.CloseAt.Local()
	}
	_ = s.featOpenAt.SetDate(openAt)
	_ = s.featCloseAt.SetDate(closeAt)
	for i := 0; i < 7; i++ {
		if cb := s.featDays[i]; cb != nil {
			cb.SetChecked(featureScheduleDaysContains(f.ScheduleDays, i))
		}
	}
	_ = s.featStart.SetDate(featureTimeOnBaseDate(f.ScheduleStart, 20, 0))
	_ = s.featEnd.SetDate(featureTimeOnBaseDate(f.ScheduleEnd, 23, 0))
	_ = s.featQuota.SetText(strconv.FormatInt(f.QuotaLimit, 10))
	_ = s.featStatus.SetText(fmt.Sprintf("%s · %s · 已收集 %d/%d", featureNameText(f.Key), featureReasonTextOrOpen(f), f.QuotaCount, f.QuotaLimit))
	s.setFeatureControlsEnabled(true)
	if f.Key == "chat" {
		s.featQuota.SetEnabled(false)
	}
	s.onFeatureModeChanged()
}

func featureReasonTextOrOpen(f clientFeatureSettings) string {
	if f.Open {
		return "可用"
	}
	if f.Reason != "" {
		return featureReasonText(f.Reason)
	}
	return "不可用"
}

func featureScheduleDaysContains(days string, weekday int) bool {
	for _, part := range strings.Split(days, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err == nil && n == weekday {
			return true
		}
	}
	return false
}

func featureTimeOnBaseDate(value string, fallbackHour, fallbackMinute int) time.Time {
	hour, minute := fallbackHour, fallbackMinute
	if t, err := time.Parse("15:04", strings.TrimSpace(value)); err == nil {
		hour, minute = t.Hour(), t.Minute()
	}
	return time.Date(2000, 1, 1, hour, minute, 0, 0, time.Local)
}

func featureDateTimeText(t time.Time) string {
	if t.IsZero() || t.Year() < 1900 {
		return "未设置"
	}
	return t.Format("2006-01-02 15:04")
}

func (s *settingsPage) onFeatureModeChanged() {
	idx := s.featMode.CurrentIndex()
	if s.featWindowRow != nil {
		s.featWindowRow.SetVisible(idx == 1)
	}
	if s.featRecurringRow != nil {
		s.featRecurringRow.SetVisible(idx == 2)
	}
	s.updateFeatureScheduleHint()
}

func (s *settingsPage) featureScheduleDaysString() string {
	parts := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		if cb := s.featDays[i]; cb != nil && cb.Checked() {
			parts = append(parts, strconv.Itoa(i))
		}
	}
	return strings.Join(parts, ",")
}

func (s *settingsPage) featureScheduleDaysLabel(days string) string {
	if strings.TrimSpace(days) == "" {
		return "每天"
	}
	names := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	out := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		if featureScheduleDaysContains(days, i) {
			out = append(out, names[i])
		}
	}
	if len(out) == 0 {
		return "每天"
	}
	return strings.Join(out, "、")
}

func (s *settingsPage) updateFeatureScheduleHint() {
	if s.featHint == nil || s.featMode == nil {
		return
	}
	switch s.featMode.CurrentIndex() {
	case 1:
		openText, closeText := "未设置", "未设置"
		if s.featOpenAt != nil {
			openText = featureDateTimeText(s.featOpenAt.Date())
		}
		if s.featCloseAt != nil {
			closeText = featureDateTimeText(s.featCloseAt.Date())
		}
		_ = s.featHint.SetText("定时窗口：" + openText + " → " + closeText + "（仅在这段时间内开放）")
	case 2:
		startText, endText := "20:00", "23:00"
		if s.featStart != nil {
			startText = s.featStart.Date().Format("15:04")
		}
		if s.featEnd != nil {
			endText = s.featEnd.Date().Format("15:04")
		}
		_ = s.featHint.SetText("每周循环：" + s.featureScheduleDaysLabel(s.featureScheduleDaysString()) + "，" + startText + "–" + endText + "；跨午夜请使用定时窗口")
	default:
		_ = s.featHint.SetText("长期开放：只要功能已开启且未达到收集上限，访客随时可以使用。")
	}
}

func (s *settingsPage) applyWindow24hPreset() {
	now := time.Now().Truncate(time.Minute)
	if s.featOpenAt != nil {
		_ = s.featOpenAt.SetDate(now)
	}
	if s.featCloseAt != nil {
		_ = s.featCloseAt.SetDate(now.Add(24 * time.Hour))
	}
	s.updateFeatureScheduleHint()
}

func (s *settingsPage) applyWorkdayEveningPreset() {
	for i := 0; i < 7; i++ {
		if cb := s.featDays[i]; cb != nil {
			cb.SetChecked(i >= 1 && i <= 5)
		}
	}
	if s.featStart != nil {
		_ = s.featStart.SetDate(featureTimeOnBaseDate("20:00", 20, 0))
	}
	if s.featEnd != nil {
		_ = s.featEnd.SetDate(featureTimeOnBaseDate("23:00", 23, 0))
	}
	s.updateFeatureScheduleHint()
}

func (s *settingsPage) setFeatureControlsEnabled(on bool) {
	for _, w := range []walk.Widget{s.featEnabled, s.featMode, s.featOpenAt, s.featCloseAt, s.featStart, s.featEnd, s.featQuota, s.saveFeatBtn, s.resetQuotaBtn, s.featWindowPreset, s.featWorkdayPreset} {
		if w != nil {
			w.SetEnabled(on)
		}
	}
	for i := 0; i < 7; i++ {
		if cb := s.featDays[i]; cb != nil {
			cb.SetEnabled(on)
		}
	}
}

func (s *settingsPage) saveFeature() {
	idx := s.featureTable.CurrentIndex()
	if idx < 0 || idx >= len(s.featureModel.rows) {
		return
	}
	f := s.featureModel.rows[idx]
	modeIdx := s.featMode.CurrentIndex()
	if modeIdx < 0 || modeIdx > 2 {
		modeIdx = 0
	}
	mode := []string{"always", "window", "recurring"}[modeIdx]
	payload := map[string]interface{}{
		"feature": f.Key,
		"enabled": s.featEnabled.Checked(),
		"mode":    mode,
	}
	switch mode {
	case "window":
		openAt := s.featOpenAt.Date().Local()
		closeAt := s.featCloseAt.Date().Local()
		if !closeAt.After(openAt) {
			showMessageBox(appTitle, "关闭时间必须晚于开放时间。请调整日期或时间。")
			return
		}
		payload["open_at"] = openAt.Format("2006-01-02T15:04")
		payload["close_at"] = closeAt.Format("2006-01-02T15:04")
		payload["schedule_days"] = ""
		payload["schedule_start"] = ""
		payload["schedule_end"] = ""
	case "recurring":
		start := s.featStart.Date().Local()
		end := s.featEnd.Date().Local()
		if !end.After(start) {
			showMessageBox(appTitle, "结束时间必须晚于开始时间；当前版本不支持跨午夜的每周循环。")
			return
		}
		payload["schedule_days"] = s.featureScheduleDaysString()
		payload["schedule_start"] = start.Format("15:04")
		payload["schedule_end"] = end.Format("15:04")
		payload["open_at"] = ""
		payload["close_at"] = ""
	default:
		payload["schedule_days"] = ""
		payload["schedule_start"] = ""
		payload["schedule_end"] = ""
		payload["open_at"] = ""
		payload["close_at"] = ""
	}
	if quotaText := strings.TrimSpace(s.featQuota.Text()); quotaText != "" {
		n, err := strconv.ParseInt(quotaText, 10, 64)
		if err != nil || n < 0 {
			showMessageBox(appTitle, "收集上限必须是不小于 0 的整数（0 表示不限）。")
			return
		}
		payload["quota_limit"] = n
	}
	s.saveFeatBtn.SetEnabled(false)
	go func() {
		err := s.app.api.UpdateFeature(context.Background(), payload)
		s.app.runOnUI(func() {
			if s.app.closed.Load() {
				return
			}
			s.saveFeatBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					s.app.handleKeyInvalid()
					return
				}
				showMessageBox(appTitle, "保存功能设置失败："+err.Error())
				return
			}
			s.loadSettings()
			s.app.loadProfile()
			_ = s.featStatus.SetText("功能设置已保存")
		})
	}()
}

func (s *settingsPage) resetFeatureQuota() {
	idx := s.featureTable.CurrentIndex()
	if idx < 0 || idx >= len(s.featureModel.rows) {
		return
	}
	f := s.featureModel.rows[idx]
	if !confirmMessageBox(appTitle, "确定要清零「"+featureNameText(f.Key)+"」的收集计数吗？") {
		return
	}
	if err := s.app.api.ResetFeatureQuota(context.Background(), f.Key); err != nil {
		showMessageBox(appTitle, "重置计数失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.featStatus.SetText("收集计数已重置")
}

func (s *settingsPage) exportLocalBackup() {
	if s.app == nil || s.app.api == nil || s.app.key == nil {
		return
	}
	dlg := new(walk.FileDialog)
	dlg.Title = "导出本地备份"
	dlg.Filter = "JSON 备份 (*.json)|*.json|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	dlg.FilePath = defaultBackupFileName(time.Now())
	saved, err := dlg.ShowSave(s.app.win)
	if err != nil {
		showMessageBox(appTitle, "选择保存位置失败："+err.Error())
		return
	}
	if !saved {
		return
	}
	path := strings.TrimSpace(dlg.FilePath)
	if path == "" {
		return
	}
	s.backupBtn.SetEnabled(false)
	_ = s.backupStatus.SetText("正在准备备份…")
	s.app.setStatus("正在导出本地备份…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		b, err := buildLocalBackup(ctx, s.app.api, s.app.key.Server, s.app.profile, func(msg string) {
			s.app.runOnUI(func() {
				if s.app.closed.Load() || s.backupStatus == nil {
					return
				}
				_ = s.backupStatus.SetText(msg)
			})
		})
		if err == nil {
			var raw []byte
			raw, err = marshalLocalBackup(b)
			if err == nil {
				err = os.WriteFile(path, raw, 0o600)
			}
		}
		s.app.runOnUI(func() {
			if s.app.closed.Load() {
				return
			}
			s.backupBtn.SetEnabled(true)
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					s.app.handleKeyInvalid()
					return
				}
				_ = s.backupStatus.SetText("导出失败")
				s.app.setStatus("导出本地备份失败")
				showMessageBox(appTitle, "导出本地备份失败："+err.Error())
				return
			}
			summary := fmt.Sprintf("%d 个提问、%d 个私聊、%d 个投票", len(b.Questions), len(b.Chats), len(b.Votes))
			_ = s.backupStatus.SetText(fmt.Sprintf("已导出 %s 到 %s", summary, filepath.Base(path)))
			s.app.setStatus("本地备份导出完成")
			showMessageBox(appTitle, "本地备份已导出：\n"+path+"\n\n包含 "+summary+"。\n备份中有提问与私聊原文，请妥善保管。")
		})
	}()
}

func (s *settingsPage) savePagePassword() {
	if err := s.app.api.UpdatePagePassword(context.Background(), s.pagePwdEdit.Text()); err != nil {
		showMessageBox(appTitle, "更新页面密码失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.securityStatus.SetText("页面访问密码已更新")
}

func (s *settingsPage) saveAskPassword() {
	if err := s.app.api.UpdateAskPassword(context.Background(), s.askPwdEdit.Text()); err != nil {
		showMessageBox(appTitle, "更新提问密码失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.securityStatus.SetText("提问密码已更新")
}

func (s *settingsPage) saveHarassment() {
	want := s.harassCheck.Checked()
	if err := s.app.api.UpdateHarassment(context.Background(), want); err != nil {
		s.harassCheck.SetChecked(!want)
		showMessageBox(appTitle, "保存防骚扰设置失败："+err.Error())
		return
	}
	_ = s.securityStatus.SetText("防骚扰设置已保存")
}

func (s *settingsPage) saveBlockWords() {
	if err := s.app.api.UpdateBlockWords(context.Background(), s.blockWordsEdit.Text()); err != nil {
		showMessageBox(appTitle, "保存屏蔽词失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.securityStatus.SetText("屏蔽词已保存")
}

func (s *settingsPage) saveStrictness() {
	strict := []string{"lax", "standard", "strict"}[s.strictSeg.CurrentIndex()]
	if err := s.app.api.UpdateModerationStrictness(context.Background(), strict); err != nil {
		showMessageBox(appTitle, "保存审核严格度失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.securityStatus.SetText("审核严格度已保存")
}

func (s *settingsPage) saveTags() {
	if err := s.app.api.UpdateTags(context.Background(), s.tagsEdit.Text(), s.showHomeCheck.Checked()); err != nil {
		showMessageBox(appTitle, "保存标签失败："+err.Error())
		return
	}
	s.loadSettings()
	_ = s.securityStatus.SetText("标签已保存")
}

func (s *settingsPage) loadKeys() {
	if s.app == nil || s.app.closed.Load() {
		return
	}
	s.keySeq++
	seq := s.keySeq
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp, err := s.app.api.ListClientKeys(ctx)
		s.app.runOnUI(func() {
			if s.app.closed.Load() || seq != s.keySeq {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					s.app.handleKeyInvalid()
					return
				}
				_ = s.keyStatus.SetText("加载设备密钥失败：" + err.Error())
				return
			}
			s.keys = resp
			s.keyModel.setRows(resp.Items)
			s.revokeKeyBtn.SetEnabled(false)
			_ = s.keyStatus.SetText(fmt.Sprintf("共 %d 个有效设备（每账号最多 %d 个，密钥有效期 %d 天）", len(resp.Items), resp.Policy.MaxActive, resp.Policy.LifetimeDays))
		})
	}()
}

func (s *settingsPage) promptStepUp(title string, withDevice bool) (device, password, code string, ok bool) {
	var dlg *walk.Dialog
	var devEdit, pwdEdit, codeEdit *walk.LineEdit
	var okBtn, cancelBtn *walk.PushButton
	children := make([]declarative.Widget, 0, 6)
	if withDevice {
		children = append(children, declarative.Composite{
			Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
			Children: []declarative.Widget{
				declarative.Label{Text: "设备名称"},
				declarative.LineEdit{AssignTo: &devEdit, Text: defaultScanDevice(), StretchFactor: 1},
			},
		})
	}
	children = append(children,
		declarative.Composite{
			Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
			Children: []declarative.Widget{
				declarative.Label{Text: "当前密码"},
				declarative.LineEdit{AssignTo: &pwdEdit, PasswordMode: true, StretchFactor: 1},
			},
		},
		declarative.Composite{
			Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
			Children: []declarative.Widget{
				declarative.Label{Text: "动态码（开启两步验证时）"},
				declarative.LineEdit{AssignTo: &codeEdit, StretchFactor: 1},
			},
		},
		declarative.Composite{
			Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
			Children: []declarative.Widget{
				declarative.HSpacer{},
				declarative.PushButton{AssignTo: &okBtn, Text: "确定"},
				declarative.PushButton{AssignTo: &cancelBtn, Text: "取消"},
			},
		},
	)
	err := declarative.Dialog{
		AssignTo: &dlg,
		Title:    title,
		Size:     declarative.Size{Width: 420, Height: 200},
		Font:     uiFont,
		Layout:   declarative.VBox{Alignment: declarative.AlignHNearVNear, Margins: declarative.Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}, Spacing: 8},
		Children: children,
	}.Create(s.app.win)
	if err != nil {
		return "", "", "", false
	}
	uiStyleButton(okBtn, uiButtonInk)
	uiStyleButton(cancelBtn, uiButtonOutline)
	uiThemeNativeControls(dlg.Handle())
	s.app.registerDialog(dlg)
	defer s.app.unregisterDialog(dlg)
	okBtn.Clicked().Attach(func() {
		if devEdit != nil {
			device = strings.TrimSpace(devEdit.Text())
		}
		password = pwdEdit.Text()
		code = strings.TrimSpace(codeEdit.Text())
		ok = true
		dlg.Close(0)
	})
	cancelBtn.Clicked().Attach(func() { dlg.Close(0) })
	dlg.Run()
	return
}

func (s *settingsPage) revokeSelectedKey() {
	idx := s.keyTable.CurrentIndex()
	if idx < 0 || idx >= len(s.keyModel.rows) {
		return
	}
	k := s.keyModel.rows[idx]
	if !confirmMessageBox(appTitle, "确定要撤销设备「"+k.DeviceName+"」的密钥吗？该设备会立即登出。") {
		return
	}
	if err := s.app.api.RevokeClientKey(context.Background(), k.ID); err != nil {
		showMessageBox(appTitle, "撤销设备失败："+err.Error())
		return
	}
	s.loadKeys()
	_ = s.keyStatus.SetText("已撤销选中设备")
}

func (s *settingsPage) revokeAllKeys() {
	_, pwd, code, ok := s.promptStepUp("撤销全部设备密钥", false)
	if !ok {
		return
	}
	if err := s.app.api.RevokeAllClientKeys(context.Background(), pwd, code); err != nil {
		showMessageBox(appTitle, "撤销全部设备失败："+err.Error())
		return
	}
	showMessageBox(appTitle, "已撤销全部设备密钥，当前设备也需要重新登录。")
	s.app.handleKeyInvalid()
}

func (s *settingsPage) createKey() {
	device, pwd, code, ok := s.promptStepUp("导出新的客户端密钥", true)
	if !ok {
		return
	}
	key, err := s.app.api.CreateClientKey(context.Background(), device, pwd, code)
	if err != nil {
		showMessageBox(appTitle, "导出密钥失败："+err.Error())
		return
	}
	raw, _ := json.MarshalIndent(key, "", "  ")
	raw = append(raw, '\n')
	dlg := new(walk.FileDialog)
	dlg.Title = "保存客户端密钥文件"
	dlg.Filter = "客户端密钥文件 (*.tbkey)|*.tbkey|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	dlg.FilePath = "tamabox-client.tbkey"
	saved, err := dlg.ShowSave(s.app.win)
	if err != nil {
		showMessageBox(appTitle, "选择保存位置失败："+err.Error())
		return
	}
	if !saved {
		return
	}
	if err := os.WriteFile(dlg.FilePath, raw, 0o600); err != nil {
		showMessageBox(appTitle, "写入密钥文件失败："+err.Error())
		return
	}
	showMessageBox(appTitle, "新密钥已保存到：\n"+dlg.FilePath+"\n请妥善保管，导入后删除该文件。")
	s.loadKeys()
}

func (s *settingsPage) setupTOTP() {
	_, pwd, code, ok := s.promptStepUp("绑定两步验证", false)
	if !ok {
		return
	}
	secret, uri, err := s.app.api.TOTPSetup(context.Background(), pwd, code)
	if err != nil {
		showMessageBox(appTitle, "生成两步验证密钥失败："+err.Error())
		return
	}
	_ = s.totpSecretView.SetText("密钥：" + secret + "\r\n\r\n" + uri)
	s.totpPendingSecret = secret
	s.totpPendingURI = uri
	s.totpEnableBtn.SetEnabled(true)
	if err := s.showTOTPQR(uri); err != nil {
		_ = s.totpStatus.SetText("已生成待确认密钥；二维码生成失败，请复制下方密钥手动添加到验证器。")
	} else {
		_ = s.totpStatus.SetText("已生成待确认密钥：用验证器扫描二维码或手动输入下方密钥，再输入动态码并确认开启。")
	}
}

func (s *settingsPage) enableTOTP() {
	code := strings.TrimSpace(s.totpCodeEdit.Text())
	if code == "" {
		showMessageBox(appTitle, "请输入验证器动态码。")
		return
	}
	codes, err := s.app.api.TOTPEnable(context.Background(), code)
	if err != nil {
		showMessageBox(appTitle, "开启两步验证失败："+err.Error())
		return
	}
	_ = s.totpSecretView.SetText("恢复码（只显示一次，请立即保存）：\r\n" + strings.Join(codes, "\r\n"))
	s.loadSettings()
	_ = s.totpStatus.SetText("两步验证已开启")
}

func (s *settingsPage) disableTOTP() {
	code := strings.TrimSpace(s.totpCodeEdit.Text())
	if code == "" {
		showMessageBox(appTitle, "请输入当前动态码。")
		return
	}
	if !confirmMessageBox(appTitle, "确定要关闭两步验证吗？") {
		return
	}
	if err := s.app.api.TOTPDisable(context.Background(), code); err != nil {
		showMessageBox(appTitle, "关闭两步验证失败："+err.Error())
		return
	}
	_ = s.totpCodeEdit.SetText("")
	s.loadSettings()
	_ = s.totpStatus.SetText("两步验证已关闭")
}

func (s *settingsPage) regenerateTOTPCodes() {
	code := strings.TrimSpace(s.totpCodeEdit.Text())
	if code == "" {
		showMessageBox(appTitle, "请输入当前动态码。")
		return
	}
	if !confirmMessageBox(appTitle, "重新生成后，旧的恢复码会立即全部失效。确定继续吗？") {
		return
	}
	s.totpRegenBtn.SetEnabled(false)
	s.app.setStatus("正在重新生成恢复码…")
	codes, err := s.app.api.TOTPRegenerateRecoveryCodes(context.Background(), code)
	if err != nil {
		s.totpRegenBtn.SetEnabled(true)
		showMessageBox(appTitle, "重新生成恢复码失败："+err.Error())
		s.app.setStatus("重新生成恢复码失败")
		return
	}
	_ = s.totpCodeEdit.SetText("")
	_ = s.totpSecretView.SetText("新的恢复码（只显示一次，请立即保存；旧恢复码已失效）：\r\n" + strings.Join(codes, "\r\n"))
	_ = s.totpStatus.SetText("两步验证：已开启（恢复码已重新生成）")
	s.totpRegenBtn.SetEnabled(true)
	s.app.setStatus("恢复码已重新生成")
}

func (s *settingsPage) deactivateAccount() {
	if !confirmMessageBox(appTitle, "停用账号会清空全部提问、回答、私聊与投票数据，且不可恢复。确定继续吗？") {
		return
	}
	_, pwd, code, ok := s.promptStepUp("确认停用账号", false)
	if !ok {
		return
	}
	if !confirmMessageBox(appTitle, "再次确认：真的要永久停用并清空账号数据吗？") {
		return
	}
	if err := s.app.api.Deactivate(context.Background(), pwd, code); err != nil {
		showMessageBox(appTitle, "停用账号失败："+err.Error())
		return
	}
	showMessageBox(appTitle, "账号已停用。")
	s.app.handleKeyInvalid()
}
