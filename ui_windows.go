//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/walk/declarative"
)

const uiServerDefault = "https://box.shiroko.one"

const (
	mainExitQuit = iota
	mainExitRelogin
)

var errFileDialogCancelled = errors.New("cancelled")

func runGUI(debug bool, keyPath string) {
	_ = debug
	cleanupUpdateCache()
	manager := newProfileManager(keyPath)
	for {
		if key, _ := manager.Active(); key == nil {
			if !runLoginWindow(manager) {
				return
			}
		}
		if key, _ := manager.Active(); key == nil {
			return
		}
		reason := runMainWindow(manager, keyPath)
		if reason == mainExitRelogin {
			continue
		}
		return
	}
}

func pickAndParseKey(owner walk.Form) (*keyFile, error) {
	dlg := new(walk.FileDialog)
	dlg.Title = "选择客户端密钥文件"
	dlg.Filter = "客户端密钥文件 (*.tbkey;*.json;*.key)|*.tbkey;*.json;*.key|所有文件 (*.*)|*.*"
	dlg.FilterIndex = 1
	ok, err := dlg.ShowOpen(owner)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errFileDialogCancelled
	}
	f, err := os.Open(dlg.FilePath)
	if err != nil {
		return nil, errors.New("无法读取密钥文件")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if err != nil {
		return nil, errors.New("读取密钥文件失败")
	}
	if len(raw) > 64*1024 {
		return nil, errors.New("密钥文件过大")
	}
	return parseKeyFile(raw)
}

func decodeQRImage(qrBase64 string) (walk.Image, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(qrBase64))
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(qrBase64))
	}
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return walk.NewBitmapFromImage(img)
}

// scanController 封装扫码登录/扫码添加站点的二维码获取与轮询。
type scanController struct {
	manager    *profileManager
	syncFn     func(func())
	onApproved func(*keyFile)
	serverEdit *walk.LineEdit
	deviceEdit *walk.LineEdit
	qrView     *walk.ImageView
	qrSlot     *walk.Composite
	status     *walk.Label
	openBtn    *walk.PushButton
	startBtn   *walk.PushButton

	mu      sync.Mutex
	stopCh  chan struct{}
	gen     int
	closed  bool
	scanURL string
}

func (c *scanController) Start() {
	server, err := validateServerURL(c.serverEdit.Text())
	if err != nil {
		_ = c.status.SetText("站点地址无效：" + err.Error())
		return
	}
	device := strings.TrimSpace(c.deviceEdit.Text())
	if device == "" {
		device = defaultScanDevice()
	}
	c.mu.Lock()
	c.gen++
	gen := c.gen
	if c.stopCh != nil {
		close(c.stopCh)
		c.stopCh = nil
	}
	stopCh := make(chan struct{})
	c.stopCh = stopCh
	c.mu.Unlock()

	_ = c.status.SetText("正在获取二维码…")
	if c.openBtn != nil {
		c.openBtn.SetEnabled(false)
	}
	if c.startBtn != nil {
		c.startBtn.SetEnabled(false)
	}
	go c.run(gen, stopCh, server, device)
}

func (c *scanController) alive(gen int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && c.gen == gen
}

func (c *scanController) applyUI(gen int, fn func()) {
	c.syncFn(func() {
		if !c.alive(gen) {
			return
		}
		fn()
	})
}

func (c *scanController) run(gen int, stopCh chan struct{}, server, device string) {
	res, err := startScan(context.Background(), server, device)
	if err != nil {
		c.applyUI(gen, func() {
			if c.startBtn != nil {
				c.startBtn.SetEnabled(true)
			}
			if c.status != nil {
				_ = c.status.SetText("获取二维码失败：" + err.Error())
			}
		})
		return
	}
	c.applyUI(gen, func() {
		c.scanURL = res.URL
		if c.startBtn != nil {
			c.startBtn.SetEnabled(true)
		}
		if c.openBtn != nil {
			c.openBtn.SetEnabled(res.URL != "")
		}
		if c.qrView != nil {
			if bmp, derr := decodeQRImage(res.QRPng); derr == nil {
				old := c.qrView.Image()
				_ = c.qrView.SetImage(bmp)
				if old != nil {
					old.Dispose()
				}
				if c.qrSlot != nil {
					c.qrSlot.SetVisible(true)
				}
			}
		}
		if c.status != nil {
			_ = c.status.SetText(fmt.Sprintf("请使用已登录提问箱的手机浏览器扫码确认（%d 秒内有效）", res.ExpiresIn))
		}
	})

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}
		if !c.alive(gen) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		status, key, err := pollScan(ctx, server, res.Code)
		cancel()
		if err != nil {
			c.applyUI(gen, func() {
				if c.status != nil {
					_ = c.status.SetText("网络异常，正在重试…")
				}
			})
			continue
		}
		switch status {
		case "pending":
			c.applyUI(gen, func() {
				if c.status != nil {
					_ = c.status.SetText("等待手机确认授权…")
				}
			})
		case "approved":
			if key == nil {
				c.applyUI(gen, func() {
					if c.startBtn != nil {
						c.startBtn.SetEnabled(true)
					}
					if c.status != nil {
						_ = c.status.SetText("站点未返回客户端密钥")
					}
				})
				return
			}
			if key.Server == "" {
				key.Server = server
			}
			c.applyUI(gen, func() {
				c.Stop()
				if c.status != nil {
					_ = c.status.SetText("已授权，正在登录…")
				}
				if c.onApproved != nil {
					c.onApproved(key)
				}
			})
			return
		default:
			c.applyUI(gen, func() {
				if c.startBtn != nil {
					c.startBtn.SetEnabled(true)
				}
				if c.openBtn != nil {
					c.openBtn.SetEnabled(false)
				}
				if c.status != nil {
					_ = c.status.SetText("二维码已过期或授权被拒绝，请重新获取")
				}
			})
			return
		}
	}
}

func (c *scanController) Stop() {
	c.mu.Lock()
	c.gen++
	if c.stopCh != nil {
		close(c.stopCh)
		c.stopCh = nil
	}
	c.mu.Unlock()
}

func (c *scanController) Close() {
	c.mu.Lock()
	c.closed = true
	c.gen++
	if c.stopCh != nil {
		close(c.stopCh)
		c.stopCh = nil
	}
	c.mu.Unlock()
}

func (c *scanController) OpenConfirm() {
	if c.scanURL == "" {
		if c.status != nil {
			_ = c.status.SetText("请先获取二维码")
		}
		return
	}
	if err := openExternalURL(c.scanURL); err != nil {
		showMessageBox(appTitle, "无法打开浏览器："+err.Error())
	}
}

// runLoginWindow 原生登录窗口：导入 .tbkey 或扫码授权。返回 true 表示已保存可用密钥。
func runLoginWindow(manager *profileManager) bool {
	var win *walk.MainWindow
	var importBtn, startBtn, openBtn *walk.PushButton
	var serverEdit, deviceEdit *walk.LineEdit
	var qrView *walk.ImageView
	var qrSlot *walk.Composite
	var statusLabel, hintLabel, qrHintLabel, noteLabel *walk.Label
	var closeBtn *walk.PushButton
	scan := &scanController{manager: manager}
	intro := newUIIntroPanel()
	lineLeft := declarative.Composite{
		StretchFactor: 1, MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1, Width: 100000},
		Background: declarative.SolidColorBrush{Color: uiColBorder},
	}
	lineRight := declarative.Composite{
		StretchFactor: 1, MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1, Width: 100000},
		Background: declarative.SolidColorBrush{Color: uiColBorder},
	}

	err := declarative.MainWindow{
		AssignTo:   &win,
		Title:      appTitle,
		Size:       declarative.Size{Width: 1000, Height: 740},
		MinSize:    declarative.Size{Width: 920, Height: 680},
		Font:       uiFont,
		Background: declarative.SolidColorBrush{Color: uiColBorder},
		Layout:     declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 1},
		Children: []declarative.Widget{
			intro.widget(),
			declarative.Composite{
				StretchFactor: 1000,
				MaxSize:       declarative.Size{Width: 100000},
				Background:    uiThemeSurfaceBrush(),
				Layout: declarative.VBox{
					Alignment: declarative.AlignHNearVNear,
					Margins:   declarative.Margins{Left: 52, Top: 32, Right: 48, Bottom: 22},
					Spacing:   8,
				},
				Children: []declarative.Widget{
					declarative.Label{Text: "SIGN IN TO WORKSPACE", Font: uiEyebrowFont},
					declarative.Label{Text: "登录你的提问箱", Font: uiDisplayFont},
					declarative.Label{Text: "选择一种方式进入工作台；密钥只保存在这台电脑上。", Font: uiSmallFont},
					declarative.Label{Text: "导入密钥文件", Font: uiSectionFont},
					declarative.Label{AssignTo: &hintLabel, Text: "在站点后台「防护设置 → 客户端登录」导出 .tbkey 文件，然后导入。", Font: uiSmallFont},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.PushButton{AssignTo: &importBtn, Text: "选择密钥文件并登录…", MinSize: declarative.Size{Width: 230, Height: 40}},
							declarative.HSpacer{},
						},
					},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 10},
						Children: []declarative.Widget{
							lineLeft,
							declarative.Label{Text: "或者使用扫码登录", Font: uiSmallFont},
							lineRight,
						},
					},
					declarative.Label{Text: "扫码登录", Font: uiSectionFont},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
						Children: []declarative.Widget{
							declarative.Composite{
								StretchFactor: 3,
								Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
								Children: []declarative.Widget{
									declarative.Label{Text: "站点地址", Font: uiSmallFont},
									declarative.LineEdit{AssignTo: &serverEdit, Text: uiServerDefault, MinSize: declarative.Size{Height: 32}},
								},
							},
							declarative.Composite{
								StretchFactor: 2,
								Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
								Children: []declarative.Widget{
									declarative.Label{Text: "设备名称", Font: uiSmallFont},
									declarative.LineEdit{AssignTo: &deviceEdit, Text: defaultScanDevice(), MinSize: declarative.Size{Height: 32}},
								},
							},
						},
					},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.PushButton{AssignTo: &startBtn, Text: "获取二维码", MinSize: declarative.Size{Width: 152, Height: 36}},
							declarative.PushButton{AssignTo: &openBtn, Text: "在浏览器中确认", MinSize: declarative.Size{Width: 164, Height: 36}},
							declarative.HSpacer{},
						},
					},
					declarative.Label{AssignTo: &statusLabel, Text: "填写站点地址后点击「获取二维码」。", Font: uiSmallFont},
					declarative.Composite{
						AssignTo:      &qrSlot,
						StretchFactor: 1,
						Visible:       false,
						Layout:        declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 18},
						Children: []declarative.Widget{
							declarative.Composite{
								MinSize:    declarative.Size{Width: 168, Height: 168},
								MaxSize:    declarative.Size{Width: 168, Height: 168},
								Background: declarative.SolidColorBrush{Color: uiColBorder},
								Layout:     declarative.VBox{Margins: declarative.Margins{Left: 1, Top: 1, Right: 1, Bottom: 1}, SpacingZero: true},
								Children: []declarative.Widget{
									declarative.ImageView{
										AssignTo: &qrView,
										MinSize:  declarative.Size{Width: 166, Height: 166},
										MaxSize:  declarative.Size{Width: 166, Height: 166},
										Mode:     declarative.ImageViewModeShrink,
									},
								},
							},
							declarative.Label{
								AssignTo:      &qrHintLabel,
								Text:          "使用已登录提问箱的手机浏览器扫描二维码，\n在确认页同意后，客户端会自动保存登录密钥。\n\n二维码仅用于本次登录，请勿分享给他人。",
								StretchFactor: 1,
								Font:          uiSmallFont,
							},
						},
					},
					declarative.VSpacer{},
					declarative.Composite{
						Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
						Children: []declarative.Widget{
							declarative.Label{AssignTo: &noteLabel, Text: "密钥经 DPAPI 加密，仅当前 Windows 账号可用。", Font: uiSmallFont},
							declarative.HSpacer{},
							declarative.PushButton{AssignTo: &closeBtn, Text: "退出", MinSize: declarative.Size{Width: 72, Height: 32}},
						},
					},
				},
			},
		},
	}.Create()
	if err != nil {
		showMessageBox(appTitle, "无法创建登录窗口："+err.Error())
		return false
	}
	uiColorLabel(hintLabel, uiColMuted)
	uiColorLabel(statusLabel, uiColMuted)
	uiColorLabel(qrHintLabel, uiColMuted)
	uiColorLabel(noteLabel, uiColMuted)
	uiStyleButton(importBtn, uiButtonInk)
	uiStyleButton(startBtn, uiButtonOutline)
	uiStyleButton(openBtn, uiButtonOutline)
	uiStyleButton(closeBtn, uiButtonOutline)
	uiThemeNativeControls(win.Handle())
	qrSlot.SetVisible(false)
	defer scan.Close()
	_ = serverEdit.SetText(uiServerDefault)
	_ = deviceEdit.SetText(defaultScanDevice())
	openBtn.SetEnabled(false)
	if icon, ierr := walk.NewIconFromResourceId(1); ierr == nil {
		_ = win.SetIcon(icon)
	}
	scan.syncFn = win.Synchronize
	scan.serverEdit = serverEdit
	scan.deviceEdit = deviceEdit
	scan.qrView = qrView
	scan.qrSlot = qrSlot
	scan.status = statusLabel
	scan.openBtn = openBtn
	scan.startBtn = startBtn
	scan.onApproved = func(k *keyFile) {
		if aerr := manager.AddProfile(k); aerr != nil {
			showMessageBox(appTitle, "保存密钥失败："+aerr.Error())
			return
		}
		win.Close()
	}

	importBtn.Clicked().Attach(func() {
		k, perr := pickAndParseKey(win)
		if perr != nil {
			if !errors.Is(perr, errFileDialogCancelled) {
				showMessageBox(appTitle, "导入密钥失败："+perr.Error())
			}
			return
		}
		if aerr := manager.AddProfile(k); aerr != nil {
			showMessageBox(appTitle, "保存密钥失败："+aerr.Error())
			return
		}
		win.Close()
	})
	startBtn.Clicked().Attach(func() { scan.Start() })
	openBtn.Clicked().Attach(func() { scan.OpenConfirm() })
	closeBtn.Clicked().Attach(func() { win.Close() })

	win.Run()
	return func() bool {
		k, _ := manager.Active()
		return k != nil
	}()
}

// ---- 主窗口 ----

type mainApp struct {
	manager *profileManager
	keyPath string
	key     *keyFile
	api     *clientAPI
	profile *clientProfile
	drafts  *draftStore

	win         *walk.MainWindow
	nav         *uiSidebar
	header      *uiPageHeader
	pageHost    *walk.Composite
	currentPage int

	qPage *questionPage
	cPage *chatPage
	vPage *votesPage
	ePage *explorePage
	iPage *insightsPage
	sPage *settingsPage

	tray          trayHandle
	poller        *notificationPoller
	updateChecker *updateChecker
	notifySnooze  *time.Timer

	closed         atomic.Bool
	exitRequested  atomic.Bool
	exitReason     int
	updateOpen     bool
	updateChecking *walk.Dialog
	profilesOpen   bool
	dialogs        map[*walk.Dialog]bool

	sizeMu    sync.Mutex
	sizeTimer *time.Timer

	profileSeq    int
	profileCancel context.CancelFunc
}

func (app *mainApp) setStatus(text string) {
	if app.header != nil {
		app.header.SetStatus(text)
	}
}

func (app *mainApp) runOnUI(fn func()) {
	if app.win == nil || app.closed.Load() {
		return
	}
	app.win.Synchronize(func() {
		if app.closed.Load() {
			return
		}
		fn()
	})
}

func (app *mainApp) registerDialog(dlg *walk.Dialog) {
	if app.dialogs == nil {
		app.dialogs = make(map[*walk.Dialog]bool)
	}
	app.dialogs[dlg] = true
}

func (app *mainApp) unregisterDialog(dlg *walk.Dialog) {
	if app.dialogs != nil {
		delete(app.dialogs, dlg)
	}
}

func (app *mainApp) closeAllDialogs() {
	if len(app.dialogs) == 0 {
		return
	}
	list := make([]*walk.Dialog, 0, len(app.dialogs))
	for dlg := range app.dialogs {
		list = append(list, dlg)
	}
	for _, dlg := range list {
		if dlg.Handle() != 0 {
			dlg.Close(0)
		}
	}
}

// requestExitLoop 结束当前主窗口消息循环：先关闭可能打开的模态窗口，再放行主窗口关闭。
// 主窗口关闭后 runMainWindow 会清理托盘/轮询并返回；exitReason 决定退出进程还是重新登录/切换站点。
func (app *mainApp) requestExitLoop(reason int) {
	if app.closed.Load() || !app.exitRequested.CompareAndSwap(false, true) {
		return
	}
	app.exitReason = reason
	app.closeAllDialogs()
	if rt, ok := app.tray.(interface{ RequestCloseWindow() }); ok && rt != nil {
		rt.RequestCloseWindow()
		return
	}
	_ = app.win.Close()
}

// handleCloseRequest 处理主窗口关闭按钮：按已保存的偏好直接执行，否则询问
// 最小化到任务栏还是关闭程序，并允许记住选择。
func (app *mainApp) handleCloseRequest(hwnd uintptr, keyPath string) {
	action := normalizeCloseAction(loadCloseConfig(keyPath).Action)
	if action == "" {
		choice, remember := promptCloseAction(hwnd)
		action = normalizeCloseAction(choice)
		if action == "" {
			return
		}
		if remember {
			_ = saveCloseConfig(keyPath, closeConfig{Action: action})
		}
	}
	if action == closeActionMinimize {
		minimizeWindowToTaskbar(hwnd)
		return
	}
	maybeOfferDesktopShortcut(keyPath, hwnd)
	app.requestExitLoop(mainExitQuit)
}

func runMainWindow(manager *profileManager, keyPath string) int {
	key, _ := manager.Active()
	if key == nil {
		return mainExitRelogin
	}
	app := &mainApp{
		manager: manager,
		keyPath: keyPath,
		key:     key,
		api:     newClientAPI(key),
	}
	app.drafts = newDraftStore(draftsPath(keyPath, key.ID))
	app.qPage = &questionPage{app: app}
	app.cPage = &chatPage{app: app}
	app.vPage = &votesPage{app: app}
	app.ePage = &explorePage{app: app}
	app.iPage = &insightsPage{app: app}
	app.sPage = &settingsPage{app: app}
	app.nav = newUISidebar([]string{"提问箱", "私聊", "投票", "探索", "洞察", "设置"}, func(i int) {
		app.switchPage(i)
	})
	app.header = newUIPageHeader(func() { app.reloadAll() })
	if err := app.buildMainWindow(); err != nil {
		showMessageBox(appTitle, "无法创建主窗口："+err.Error())
		return mainExitQuit
	}
	app.updateChecker = newUpdateChecker(manager)
	app.updateChecker.SetUI(
		func(fn func()) { app.runOnUI(fn) },
		func() uintptr { return uintptr(app.win.Handle()) },
		app.showUpdateChecking,
		app.closeUpdateChecking,
	)

	desktopUpdates.SetUI("native://app", func(page string) {
		app.runOnUI(func() { app.showUpdateDialog() })
	}, func() {
		app.runOnUI(func() { app.requestExitLoop(mainExitQuit) })
	})

	hwnd := uintptr(app.win.Handle())
	if tray, err := StartDesktopTray(hwnd, "",
		func(target string) {
			app.runOnUI(func() { app.handleNavigate(target) })
		},
		func() {
			maybeOfferDesktopShortcut(keyPath, hwnd)
			app.requestExitLoop(mainExitQuit)
		},
		func() {
			app.handleCloseRequest(hwnd, keyPath)
		},
		app.updateChecker.CheckManual,
	); err == nil && tray != nil {
		app.tray = tray
	}
	setDesktopTargetHandler(app.handleNotificationTarget)
	app.poller = startNotificationPollerWithHook(manager, func() {
		app.runOnUI(func() { app.handleKeyInvalid() })
	})
	if tr, ok := app.tray.(*trayController); ok {
		tr.SetNotificationActions(
			func() { app.runOnUI(app.openLatestNotification) },
			func() { app.runOnUI(app.markLatestNotificationRead) },
			func() { app.runOnUI(app.snoozeLatestNotification) },
		)
		tr.SetShortcutAction(func() {
			app.runOnUI(func() {
				if err := addDesktopShortcut(keyPath); err != nil {
					showMessageBox(appTitle, "添加桌面快捷方式失败：\n"+err.Error())
					return
				}
				app.setStatus("已添加快捷方式到桌面")
				notifyDesktop(appTitle, "已添加快捷方式到桌面")
			})
		})
	}
	app.updateChecker.StartStartupCheck(keyPath)

	app.loadProfile()
	app.qPage.loadFirstPage()

	app.win.Run()

	// 关窗前把还在防抖窗口里的回答/私聊文字落盘，避免最后几个字来不及保存。
	app.flushDrafts()
	if app.profileCancel != nil {
		app.profileCancel()
	}
	if app.notifySnooze != nil {
		app.notifySnooze.Stop()
	}
	setDesktopTargetHandler(nil)
	if app.poller != nil {
		app.poller.Stop()
	}
	if app.tray != nil {
		app.tray.Close()
	}
	app.closed.Store(true)
	app.saveWindowSizeNow()
	app.win.Dispose()
	if app.exitReason == mainExitRelogin {
		return mainExitRelogin
	}
	return mainExitQuit
}

func (app *mainApp) buildMainWindow() error {
	width, height := loadWindowSize(windowConfigPath(app.keyPath))
	if width < 1120 {
		width = 1240
	}
	if height < 760 {
		height = 840
	}
	width, height = uiFitWindowToWorkArea(width, height, 1120, 760)
	err := declarative.MainWindow{
		AssignTo:   &app.win,
		Title:      appTitle,
		Size:       declarative.Size{Width: width, Height: height},
		MinSize:    declarative.Size{Width: 1120, Height: 760},
		Font:       uiFont,
		Background: uiThemeBgBrush(),
		Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
		Children: []declarative.Widget{
			declarative.Composite{
				Layout:        declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
				StretchFactor: 1,
				Children: []declarative.Widget{
					app.nav.widget(),
					declarative.Composite{
						StretchFactor: 1000,
						MaxSize:       declarative.Size{Width: 100000},
						Background:    uiThemeBgBrush(),
						Layout:        declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
						Children: []declarative.Widget{
							app.header.widget(),
							declarative.Composite{
								AssignTo: &app.pageHost,
								// 页头是固定高度，页面本体应吃掉全部剩余高度。两者若同为 1，
								// walk 会把富余高度按比例分给页头（被 MaxSize 截断）和页面，
								// 导致下方出现一条永远用不上的空白带。
								StretchFactor: 1000,
								Background:    uiThemeBgBrush(),
								Layout:        declarative.VBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, SpacingZero: true},
								Children: []declarative.Widget{
									app.qPage.page(),
									app.cPage.page(),
									app.vPage.page(),
									app.ePage.page(),
									app.iPage.page(),
									app.sPage.page(),
								},
							},
						},
					},
				},
			},
		},
	}.Create()
	if err != nil {
		return err
	}
	uiCenterWindowOnWorkArea(app.win.Handle())
	if icon, ierr := walk.NewIconFromResourceId(1); ierr == nil {
		_ = app.win.SetIcon(icon)
	}
	app.nav.onProfiles = func() { app.showProfilesDialog() }
	app.nav.onUpdate = func() {
		if app.updateChecker != nil {
			app.updateChecker.CheckManual()
		}
	}
	app.qPage.bind()
	app.cPage.bind()
	app.vPage.bind()
	app.ePage.bind()
	app.iPage.bind()
	app.sPage.bind()
	app.win.DropFiles().Attach(app.handleDroppedFiles)
	uiThemeNativeControls(app.win.Handle())
	app.switchPage(0)
	app.win.BoundsChanged().Attach(func() {
		if app.closed.Load() {
			return
		}
		sz := app.win.Size()
		if sz.Width < 640 || sz.Height < 480 {
			return
		}
		app.sizeMu.Lock()
		if app.sizeTimer != nil {
			app.sizeTimer.Stop()
		}
		path := windowConfigPath(app.keyPath)
		app.sizeTimer = time.AfterFunc(700*time.Millisecond, func() {
			_ = saveWindowSize(path, sz.Width, sz.Height)
		})
		app.sizeMu.Unlock()
	})
	return nil
}

func (app *mainApp) switchPage(index int) {
	if app.win == nil || app.closed.Load() || index < 0 || index > 5 {
		return
	}
	roots := []*walk.Composite{}
	for _, p := range []*walk.Composite{app.qPage.root, app.cPage.root, app.vPage.root, app.ePage.root, app.iPage.root, app.sPage.root} {
		roots = append(roots, p)
	}
	// 先全部收起再显示目标页：若新旧页面短暂同时可见，walk 计算最小尺寸时
	// 会把两页的高度相加，并在布局时把窗口永久撑高（大屏上会把标题栏顶出屏幕）。
	if app.win != nil {
		app.win.SetSuspended(true)
	}
	for _, r := range roots {
		if r != nil {
			r.SetVisible(false)
		}
	}
	if roots[index] != nil {
		roots[index].SetVisible(true)
	}
	if app.win != nil {
		app.win.SetSuspended(false)
	}
	app.currentPage = index
	if app.nav != nil {
		app.nav.SetActive(index)
	}
	titles := []string{"提问箱", "私聊", "投票", "探索", "洞察", "设置"}
	subtitles := []string{
		"查看、筛选并回复提问",
		"在桌面端继续每一段对话",
		"发起投票，收取大家的想法",
		"发现公开的箱主与投票",
		"查看自己的数据与趋势",
		"账号、功能与安全",
	}
	if app.header != nil {
		app.header.SetPage(titles[index], subtitles[index], index)
	}
	switch index {
	case 1:
		app.cPage.ensureLoaded()
	case 2:
		app.vPage.ensureLoaded()
	case 3:
		app.ePage.ensureLoaded()
	case 4:
		app.iPage.ensureLoaded()
	case 5:
		app.sPage.ensureLoaded()
	}
}

func (app *mainApp) saveWindowSizeNow() {
	if app.win == nil {
		return
	}
	sz := app.win.Size()
	if sz.Width >= 640 && sz.Height >= 480 {
		_ = saveWindowSize(windowConfigPath(app.keyPath), sz.Width, sz.Height)
	}
}

func (app *mainApp) reloadAll() {
	app.loadProfile()
	app.qPage.loadFirstPage()
	if app.cPage.loaded {
		app.cPage.loadFirstPage()
	}
	if app.vPage != nil && app.vPage.loaded {
		app.vPage.loadFirstPage()
	}
	if app.sPage != nil && app.sPage.loaded {
		app.sPage.loadSettings()
	}
	if app.ePage != nil && (app.ePage.loaded || app.currentPage == 3) {
		app.ePage.loadFirstPage()
	}
	if app.iPage != nil && (app.iPage.loaded || app.currentPage == 4) {
		app.iPage.load()
	}
}

func (app *mainApp) flushDrafts() {
	if app.qPage != nil {
		app.qPage.flushAnswerDraft()
		app.qPage.flushFollowUpDraft()
	}
	if app.cPage != nil {
		app.cPage.flushChatDraft()
	}
}

func (app *mainApp) handleDroppedFiles(files []string) {
	if len(files) == 0 {
		return
	}
	for _, path := range files {
		if err := validateUploadImageFile(path); err != nil {
			continue
		}
		switch app.currentPage {
		case 0:
			if app.qPage != nil && app.qPage.answerComposing && app.qPage.detail != nil {
				app.qPage.setAnswerImage(path, false)
				app.setStatus("已添加拖入的回答图片")
				return
			}
		case 1:
			if app.cPage != nil && app.cPage.detail != nil && app.cPage.detail.CanSend &&
				app.cPage.detail.ChatEnabled && !app.cPage.detail.IsClosed {
				app.cPage.setChatImage(path, false)
				app.setStatus("已添加拖入的私聊图片")
				return
			}
		}
		showMessageBox(appTitle, "请先点「写回答」进入回答编辑，或选择一个可发送的私聊会话，再拖入图片。")
		return
	}
	showMessageBox(appTitle, "拖入的文件不是可用的图片（支持 PNG、JPEG、GIF、WebP，最大 5MB）。")
}

func (app *mainApp) loadProfile() {
	if app.profileCancel != nil {
		app.profileCancel()
	}
	app.profileSeq++
	seq := app.profileSeq
	app.setStatus("正在加载账号资料…")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	app.profileCancel = cancel
	go func() {
		defer cancel()
		p, err := app.api.Profile(ctx)
		app.runOnUI(func() {
			if app.closed.Load() || seq != app.profileSeq {
				return
			}
			app.profileCancel = nil
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					app.handleKeyInvalid()
					return
				}
				app.setStatus("加载账号资料失败：" + err.Error())
				return
			}
			app.profile = p
			app.applyProfile()
			app.setStatus("账号资料已加载")
		})
	}()
}

func uiTruncate(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func (app *mainApp) applyProfile() {
	p := app.profile
	if p == nil {
		return
	}
	name := strings.TrimSpace(p.User.Name)
	if name == "" {
		name = p.User.Domain
	}
	site := strings.TrimRight(app.key.Server, "/")
	if u, err := url.Parse(site); err == nil && u.Host != "" {
		site = u.Host
	}
	if app.nav != nil {
		line := p.User.Domain + " · " + site
		app.nav.SetAccount(uiTruncate(name, 12), uiTruncate(line, 28))
	}
	if app.qPage != nil {
		app.qPage.applyLimits(p)
	}
	if app.cPage != nil {
		app.cPage.applyLimits(p)
	}
}

// applySettingsProfile 用设置接口返回的用户与限额更新当前资料，避免保存设置后再重复请求 /profile。
func (app *mainApp) applySettingsProfile(got *clientSettings) {
	if got == nil {
		return
	}
	if app.profile == nil {
		app.profile = &clientProfile{}
	}
	app.profile.User.Name = got.User.Name
	app.profile.User.Domain = got.User.Domain
	app.profile.User.Language = got.User.Language
	app.profile.User.AllowChat = got.User.AllowChat
	app.profile.User.ChatMaxMessages = got.User.ChatMaxMessages
	app.profile.Limits.AnswerContentLen = got.Limits.AnswerContentLen
	app.profile.Limits.FollowUpContentLen = got.Limits.FollowUpContentLen
	app.profile.Limits.ChatMessageLen = got.Limits.ChatMessageLen
	app.profile.Limits.ChatMaxMessages = got.Limits.ChatMaxMessages
	app.profile.Limits.MaxFollowUpCount = got.Limits.MaxFollowUpCount
	app.applyProfile()
}

func (app *mainApp) handleKeyInvalid() {
	if app.closed.Load() || app.exitRequested.Load() {
		return
	}
	cur, _ := app.manager.Active()
	if app.key != nil && cur != nil && cur.ID == app.key.ID && cur.Token == app.key.Token {
		_ = app.manager.ResetActive()
		// 若是通知轮询已经清理过当前密钥，则由轮询侧负责提示，避免重复弹气泡。
		if key, _ := app.manager.Active(); key == nil {
			notifyDesktop(appTitle, "客户端登录已失效，请重新导入密钥或扫码登录。")
		} else {
			notifyDesktop(appTitle, "当前站点登录已失效，已切换到其他站点。")
		}
	}
	app.requestExitLoop(mainExitRelogin)
}

func (app *mainApp) restartForProfileChange() {
	if app.closed.Load() {
		return
	}
	cur, _ := app.manager.Active()
	if cur == nil || app.key == nil || cur.ID != app.key.ID || cur.Token != app.key.Token || cur.Server != app.key.Server {
		app.requestExitLoop(mainExitRelogin)
		return
	}
	app.reloadAll()
}

func (app *mainApp) handleNavigate(target string) {
	switch {
	case target == "native://update" || strings.HasPrefix(target, "native://"):
		app.showUpdateDialog()
	case target == "profiles":
		app.showProfilesDialog()
	case target == "import":
		app.importKeyFromFile()
	}
}

func (app *mainApp) importKeyFromFile() {
	k, err := pickAndParseKey(app.win)
	if err != nil {
		if !errors.Is(err, errFileDialogCancelled) {
			showMessageBox(appTitle, "导入密钥失败："+err.Error())
		}
		return
	}
	if err := app.manager.AddProfile(k); err != nil {
		showMessageBox(appTitle, "保存密钥失败："+err.Error())
		return
	}
	app.restartForProfileChange()
}

func (app *mainApp) handleNotificationTarget(target string) bool {
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, "native://") {
		app.runOnUI(func() {
			showWindowForeground(uintptr(app.win.Handle()))
			app.showUpdateDialog()
		})
		return true
	}
	id, chatToken := parseNotificationTarget(target)
	if id > 0 {
		app.runOnUI(func() {
			showWindowForeground(uintptr(app.win.Handle()))
			app.switchPage(0)
			if app.qPage != nil {
				app.qPage.openQuestion(id)
			}
		})
		return true
	}
	if chatToken != "" {
		app.runOnUI(func() {
			showWindowForeground(uintptr(app.win.Handle()))
			app.switchPage(1)
			if app.cPage != nil {
				app.cPage.openConversation(chatToken)
			}
		})
		return true
	}
	return false
}

// parseNotificationTarget 解析通知中的站内链接：
// 提问 /_/<domain>/<id>（或 /questions/<id>），私聊 /_/<domain>/chat/<token>。
func (app *mainApp) latestNotificationAction() *clientNotificationAction {
	if app == nil || app.poller == nil {
		return nil
	}
	return app.poller.latestAction()
}

func (app *mainApp) openLatestNotification() {
	act := app.latestNotificationAction()
	if act == nil {
		showMessageBox(appTitle, "还没有收到新的提问通知。")
		return
	}
	if act.Target != "" && app.handleNotificationTarget(act.Target) {
		return
	}
	if act.QuestionID > 0 {
		showWindowForeground(uintptr(app.win.Handle()))
		app.switchPage(0)
		if app.qPage != nil {
			app.qPage.openQuestion(act.QuestionID)
		}
		return
	}
	showMessageBox(appTitle, "这条通知没有可打开的站点内链接。")
}

func (app *mainApp) markLatestNotificationRead() {
	act := app.latestNotificationAction()
	if act == nil || act.QuestionID == 0 {
		showMessageBox(appTitle, "还没有可标记的新提问通知。")
		return
	}
	id := act.QuestionID
	app.setStatus(fmt.Sprintf("正在将提问 #%d 标记为已读…", id))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := app.api.QuestionSetRead(ctx, id)
		app.runOnUI(func() {
			if app.closed.Load() {
				return
			}
			if err != nil {
				if errors.Is(err, errClientKeyInvalid) {
					app.handleKeyInvalid()
					return
				}
				app.setStatus("标记最新提问已读失败")
				notifyDesktop(appTitle, "标记已读失败："+err.Error())
				return
			}
			if app.qPage != nil {
				app.qPage.markReadLocally(id)
			}
			app.setStatus(fmt.Sprintf("已将最新提问 #%d 标记为已读", id))
			notifyDesktop(appTitle, fmt.Sprintf("已将提问 #%d 标记为已读", id))
		})
	}()
}

func (app *mainApp) snoozeLatestNotification() {
	act := app.latestNotificationAction()
	if act == nil {
		showMessageBox(appTitle, "还没有可稍后提醒的提问通知。")
		return
	}
	if app.notifySnooze != nil {
		app.notifySnooze.Stop()
	}
	copyValue := *act
	app.notifySnooze = time.AfterFunc(10*time.Minute, func() {
		app.runOnUI(func() {
			app.notifySnooze = nil
			notifyDesktopWithClick(copyValue.Title, copyValue.Body, copyValue.Target)
		})
	})
	app.setStatus("已设置 10 分钟后再次提醒最新提问")
	notifyDesktop(appTitle, "已设置 10 分钟后再提醒这条提问。")
}

func parseNotificationTarget(raw string) (uint, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0, ""
	}
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return 0, ""
	}
	parts := strings.Split(p, "/")
	if len(parts) == 4 && parts[0] == "_" && parts[2] == "chat" && parts[3] != "" {
		return 0, parts[3]
	}
	if len(parts) == 3 && parts[0] == "_" {
		if n, err := strconv.ParseUint(parts[2], 10, 64); err == nil && n > 0 {
			return uint(n), ""
		}
	}
	if len(parts) >= 2 && parts[len(parts)-2] == "questions" {
		if n, err := strconv.ParseUint(parts[len(parts)-1], 10, 64); err == nil && n > 0 {
			return uint(n), ""
		}
	}
	return 0, ""
}

func openURLs(urls []string) {
	for _, u := range urls {
		if strings.TrimSpace(u) == "" {
			continue
		}
		if err := openExternalURL(u); err != nil {
			showMessageBox(appTitle, "无法打开链接："+err.Error())
			return
		}
	}
}

// ---- 站点管理 ----

type profileModel struct {
	walk.TableModelBase
	rows     []*keyFile
	activeID string
	list     *uiList
}

func (m *profileModel) RowCount() int { return len(m.rows) }

func (m *profileModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) || m.rows[row] == nil {
		return ""
	}
	p := m.rows[row]
	switch col {
	case 0:
		if p.ID == m.activeID {
			return "✓ 当前"
		}
		return ""
	case 1:
		if strings.TrimSpace(p.Device) == "" {
			return "未命名设备"
		}
		return p.Device
	case 2:
		return p.Server
	}
	return ""
}

func (m *profileModel) setRows(rows []*keyFile, activeID string) {
	cp := make([]*keyFile, 0, len(rows))
	for _, p := range rows {
		cp = append(cp, cloneKey(p))
	}
	m.rows = cp
	m.activeID = activeID
	if m.list != nil {
		items := make([]uiListItem, 0, len(cp))
		for _, p := range cp {
			if p == nil {
				continue
			}
			device := strings.TrimSpace(p.Device)
			if device == "" {
				device = "未命名设备"
			}
			status := ""
			if p.ID == activeID {
				status = "当前使用"
			}
			items = append(items, uiListItem{
				Title:     device,
				Subtitle:  p.Server,
				Trailing:  status,
				Emphasize: p.ID == activeID,
			})
		}
		m.list.SetItems(items)
	}
	m.PublishRowsReset()
}

func (app *mainApp) showProfilesDialog() {
	if app.closed.Load() || app.profilesOpen {
		return
	}
	app.profilesOpen = true
	defer func() { app.profilesOpen = false }()
	var dlg *walk.Dialog
	var table *uiList
	var importBtn, switchBtn, deleteBtn, closeBtn *walk.PushButton
	var serverEdit, deviceEdit *walk.LineEdit
	var startBtn, openBtn *walk.PushButton
	var qrView *walk.ImageView
	var qrSlot *walk.Composite
	var statusLabel, descLabel, qrHintLabel *walk.Label
	model := &profileModel{}
	table = newUIList(62, "还没有保存的站点")
	model.list = table
	tableWidget := table.widget()
	tableWidget.MinSize = declarative.Size{Height: 142}
	refresh := func() {
		profiles, activeID := app.manager.Profiles()
		model.setRows(profiles, activeID)
	}
	refresh()
	activeChanged := false
	scan := &scanController{manager: app.manager}

	err := declarative.Dialog{
		AssignTo:   &dlg,
		Title:      "站点管理",
		Size:       declarative.Size{Width: 860, Height: 700},
		MinSize:    declarative.Size{Width: 780, Height: 620},
		Font:       uiFont,
		Background: uiThemeBgBrush(),
		Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, Margins: declarative.Margins{Left: 26, Top: 18, Right: 26, Bottom: 16}, Spacing: 8},
		Children: []declarative.Widget{
			declarative.Label{Text: "站点管理", Font: uiDisplayFont},
			declarative.Label{AssignTo: &descLabel, Text: "同一时间只使用一个激活站点；切换后其他站点会暂时退到后台。", Font: uiSmallFont},
			declarative.Label{Text: "已保存的站点", Font: uiSectionFont},
			tableWidget,
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 6},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &importBtn, Text: "导入密钥文件…", MinSize: declarative.Size{Width: 126, Height: 32}},
					declarative.PushButton{AssignTo: &switchBtn, Text: "切换到此站点", MinSize: declarative.Size{Height: 32}},
					declarative.PushButton{AssignTo: &deleteBtn, Text: "删除站点", MinSize: declarative.Size{Height: 32}},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &closeBtn, Text: "关闭", MinSize: declarative.Size{Width: 72, Height: 32}},
				},
			},
			declarative.Composite{MinSize: declarative.Size{Height: 1}, MaxSize: declarative.Size{Height: 1}, Background: declarative.SolidColorBrush{Color: uiColBorder}},
			declarative.Label{Text: "扫码添加站点", Font: uiSectionFont},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						StretchFactor: 3,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "站点地址", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &serverEdit, Text: uiServerDefault, MinSize: declarative.Size{Height: 32}},
						},
					},
					declarative.Composite{
						StretchFactor: 2,
						Layout:        declarative.VBox{MarginsZero: true, Spacing: 4},
						Children: []declarative.Widget{
							declarative.Label{Text: "设备名称", Font: uiSmallFont},
							declarative.LineEdit{AssignTo: &deviceEdit, Text: defaultScanDevice(), MinSize: declarative.Size{Height: 32}},
						},
					},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &startBtn, Text: "获取二维码", MinSize: declarative.Size{Width: 140, Height: 34}},
					declarative.PushButton{AssignTo: &openBtn, Text: "在浏览器中确认", MinSize: declarative.Size{Width: 152, Height: 34}},
					declarative.Label{AssignTo: &statusLabel, Text: "扫码授权后自动添加并切换站点。", StretchFactor: 1, Font: uiSmallFont},
				},
			},
			declarative.Composite{
				AssignTo:      &qrSlot,
				Visible:       false,
				StretchFactor: 1,
				Layout:        declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 16},
				Children: []declarative.Widget{
					declarative.Composite{
						MinSize:    declarative.Size{Width: 152, Height: 152},
						MaxSize:    declarative.Size{Width: 152, Height: 152},
						Background: declarative.SolidColorBrush{Color: uiColBorder},
						Layout:     declarative.VBox{Margins: declarative.Margins{Left: 1, Top: 1, Right: 1, Bottom: 1}, SpacingZero: true},
						Children: []declarative.Widget{
							declarative.ImageView{
								AssignTo: &qrView,
								MinSize:  declarative.Size{Width: 150, Height: 150},
								MaxSize:  declarative.Size{Width: 150, Height: 150},
								Mode:     declarative.ImageViewModeShrink,
							},
						},
					},
					declarative.Label{AssignTo: &qrHintLabel, Text: "使用已登录提问箱的手机浏览器扫码确认。\n确认后，此站点会自动添加为当前站点。\n\n二维码仅用于本次授权，请勿分享给他人。", StretchFactor: 1, Font: uiSmallFont},
				},
			},
		},
	}.Create(app.win)
	if err != nil {
		showMessageBox(appTitle, "无法打开站点管理："+err.Error())
		return
	}
	uiColorLabel(descLabel, uiColMuted)
	uiColorLabel(statusLabel, uiColMuted)
	uiColorLabel(qrHintLabel, uiColMuted)
	uiStyleButton(importBtn, uiButtonInk)
	uiStyleButton(deleteBtn, uiButtonDanger)
	uiThemeNativeControls(dlg.Handle())
	qrSlot.SetVisible(false)
	app.registerDialog(dlg)
	defer app.unregisterDialog(dlg)
	defer scan.Close()
	_ = serverEdit.SetText(uiServerDefault)
	_ = deviceEdit.SetText(defaultScanDevice())
	openBtn.SetEnabled(false)
	switchBtn.SetEnabled(false)
	deleteBtn.SetEnabled(false)
	table.CurrentIndexChanged().Attach(func() {
		idx := table.CurrentIndex()
		hasSel := idx >= 0 && idx < len(model.rows)
		switchBtn.SetEnabled(hasSel)
		deleteBtn.SetEnabled(hasSel)
	})

	scan.syncFn = dlg.Synchronize
	scan.serverEdit = serverEdit
	scan.deviceEdit = deviceEdit
	scan.qrView = qrView
	scan.qrSlot = qrSlot
	scan.status = statusLabel
	scan.openBtn = openBtn
	scan.startBtn = startBtn
	scan.onApproved = func(k *keyFile) {
		if aerr := app.manager.AddProfile(k); aerr != nil {
			showMessageBox(appTitle, "保存密钥失败："+aerr.Error())
			return
		}
		activeChanged = true
		dlg.Close(0)
	}

	importBtn.Clicked().Attach(func() {
		k, perr := pickAndParseKey(dlg)
		if perr != nil {
			if !errors.Is(perr, errFileDialogCancelled) {
				showMessageBox(appTitle, "导入密钥失败："+perr.Error())
			}
			return
		}
		if aerr := app.manager.AddProfile(k); aerr != nil {
			showMessageBox(appTitle, "保存密钥失败："+aerr.Error())
			return
		}
		activeChanged = true
		dlg.Close(0)
	})
	switchBtn.Clicked().Attach(func() {
		idx := table.CurrentIndex()
		if idx < 0 || idx >= len(model.rows) {
			return
		}
		p := model.rows[idx]
		if p.ID == model.activeID {
			_ = statusLabel.SetText("该站点已经是当前站点")
			return
		}
		if aerr := app.manager.Activate(p.ID); aerr != nil {
			showMessageBox(appTitle, "切换站点失败："+aerr.Error())
			return
		}
		activeChanged = true
		dlg.Close(0)
	})
	deleteBtn.Clicked().Attach(func() {
		idx := table.CurrentIndex()
		if idx < 0 || idx >= len(model.rows) {
			return
		}
		p := model.rows[idx]
		if !confirmMessageBox(appTitle, "确定要删除站点「"+p.Server+"」吗？") {
			return
		}
		before, _ := app.manager.Active()
		beforeID := ""
		if before != nil {
			beforeID = before.ID
		}
		if derr := app.manager.Delete(p.ID); derr != nil {
			showMessageBox(appTitle, "删除站点失败："+derr.Error())
			return
		}
		after, _ := app.manager.Active()
		afterID := ""
		if after != nil {
			afterID = after.ID
		}
		if afterID != beforeID {
			activeChanged = true
			dlg.Close(0)
			return
		}
		refresh()
	})
	closeBtn.Clicked().Attach(func() { dlg.Close(0) })
	startBtn.Clicked().Attach(func() { scan.Start() })
	openBtn.Clicked().Attach(func() { scan.OpenConfirm() })

	dlg.Run()
	scan.Close()
	if activeChanged {
		app.restartForProfileChange()
	}
}

// ---- 更新窗口 ----

func formatBytesUI(n int64) string {
	if n < 0 {
		return "未知大小"
	}
	units := []string{"B", "KB", "MB", "GB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// showUpdateChecking 显示或置前“正在检查更新”提示，避免用户点击后不知道是否已开始检查。
func (app *mainApp) showUpdateChecking() {
	if app.closed.Load() {
		return
	}
	if app.updateChecking != nil && app.updateChecking.Handle() != 0 {
		bringWindowToForeground(uintptr(app.updateChecking.Handle()))
		return
	}
	var owner walk.Form
	if app.win != nil && app.win.Visible() {
		if r, _, _ := procIsIconic.Call(uintptr(app.win.Handle())); r == 0 {
			owner = app.win
		}
	}
	var dlg *walk.Dialog
	err := declarative.Dialog{
		AssignTo:   &dlg,
		Title:      appTitle + " 检查更新",
		Size:       declarative.Size{Width: 360, Height: 150},
		MinSize:    declarative.Size{Width: 320, Height: 130},
		Font:       uiFont,
		Background: uiThemeBgBrush(),
		Layout: declarative.VBox{
			Alignment: declarative.AlignHNearVNear,
			Margins:   declarative.Margins{Left: 22, Top: 18, Right: 22, Bottom: 16},
			Spacing:   14,
		},
		Children: []declarative.Widget{
			declarative.Label{Text: "正在检查更新，请稍候…", Font: uiFont},
			declarative.ProgressBar{MarqueeMode: true, MinSize: declarative.Size{Height: 14}},
		},
	}.Create(owner)
	if err != nil {
		return
	}
	uiThemeNativeControls(dlg.Handle())
	app.registerDialog(dlg)
	app.updateChecking = dlg
	dlg.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		app.unregisterDialog(dlg)
		if app.updateChecking == dlg {
			app.updateChecking = nil
		}
	})
	dlg.Show()
	bringWindowToForeground(uintptr(dlg.Handle()))
	// 首次 Show 后系统可能把焦点交回 owner，稍后再置前一次确保对话框留在前台。
	time.AfterFunc(120*time.Millisecond, func() {
		app.runOnUI(func() {
			if app.updateChecking == dlg && dlg.Handle() != 0 {
				bringWindowToForeground(uintptr(dlg.Handle()))
			}
		})
	})
}

func (app *mainApp) closeUpdateChecking() {
	dlg := app.updateChecking
	app.updateChecking = nil
	if dlg != nil && dlg.Handle() != 0 {
		dlg.Close(0)
	}
}

func (app *mainApp) showUpdateDialog() {
	if app.closed.Load() || app.updateOpen {
		return
	}
	app.updateOpen = true
	showWindowForeground(uintptr(app.win.Handle()))

	var dlg *walk.Dialog
	var titleLabel, versionLabel, bytesLabel, speedLabel, statusLabel, hintLabel, errLabel, releaseLabel *walk.Label
	var progress *walk.ProgressBar
	var retryBtn, closeBtn, releaseBtn *walk.PushButton
	var releaseRow *walk.Composite

	err := declarative.Dialog{
		AssignTo:   &dlg,
		Title:      appTitle + " 更新",
		Size:       declarative.Size{Width: 540, Height: 410},
		MinSize:    declarative.Size{Width: 480, Height: 370},
		Font:       uiFont,
		Background: uiThemeBgBrush(),
		Layout:     declarative.VBox{Alignment: declarative.AlignHNearVNear, Margins: declarative.Margins{Left: 24, Top: 18, Right: 24, Bottom: 16}, Spacing: 8},
		Children: []declarative.Widget{
			declarative.Label{AssignTo: &titleLabel, Text: "正在更新" + appTitle, Font: uiDisplayFont},
			declarative.Label{AssignTo: &versionLabel, Text: "正在准备下载…"},
			declarative.ProgressBar{AssignTo: &progress, MinValue: 0, MaxValue: 100, Value: 0, MinSize: declarative.Size{Height: 16}},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 12},
				Children: []declarative.Widget{
					declarative.Label{AssignTo: &bytesLabel, Text: "0 B / 未知大小"},
					declarative.Label{AssignTo: &speedLabel, Text: "", StretchFactor: 1},
				},
			},
			declarative.Label{AssignTo: &statusLabel, Text: "正在连接下载服务器…"},
			declarative.Label{AssignTo: &hintLabel, Text: "更新期间请保持客户端运行；下载完成后会自动关闭客户端并启动新版本。", StretchFactor: 1},
			declarative.Label{AssignTo: &errLabel, Text: ""},
			declarative.Composite{
				AssignTo: &releaseRow,
				Visible:  false,
				Layout:   declarative.HBox{Alignment: declarative.AlignHNearVCenter, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.Label{AssignTo: &releaseLabel, Text: "", Font: uiSmallFont, StretchFactor: 1},
					declarative.PushButton{AssignTo: &releaseBtn, Text: "打开发布页", MinSize: declarative.Size{Width: 104, Height: 30}},
				},
			},
			declarative.Composite{
				Layout: declarative.HBox{Alignment: declarative.AlignHNearVNear, MarginsZero: true, Spacing: 8},
				Children: []declarative.Widget{
					declarative.PushButton{AssignTo: &retryBtn, Text: "重试下载"},
					declarative.HSpacer{},
					declarative.PushButton{AssignTo: &closeBtn, Text: "关闭"},
				},
			},
		},
	}.Create(app.win)
	if err != nil {
		app.updateOpen = false
		showMessageBox(appTitle, "无法打开更新窗口："+err.Error())
		return
	}
	uiColorLabel(versionLabel, uiColSecondary)
	uiColorLabel(bytesLabel, uiColMuted)
	uiColorLabel(speedLabel, uiColMuted)
	uiColorLabel(statusLabel, uiColText)
	uiColorLabel(hintLabel, uiColMuted)
	uiColorLabel(errLabel, uiColDanger)
	uiColorLabel(releaseLabel, uiColSecondary)
	uiStyleButton(retryBtn, uiButtonInk)
	uiStyleButton(closeBtn, uiButtonOutline)
	uiStyleButton(releaseBtn, uiButtonOutline)
	uiThemeNativeControls(dlg.Handle())
	app.registerDialog(dlg)
	retryBtn.SetEnabled(false)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopPolling := func() { stopOnce.Do(func() { close(stopCh) }) }
	var closed atomic.Bool
	dlg.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		closed.Store(true)
		stopPolling()
		app.unregisterDialog(dlg)
		app.updateOpen = false
	})

	stateText := map[string]string{
		updateStateIdle:           "等待开始下载…",
		updateStateConnecting:     "正在连接下载服务器…",
		updateStateDownloading:    "正在下载更新…",
		updateStateSwitchingProxy: "正在使用国内加速镜像重试…",
		updateStateVerifying:      "正在校验安装包…",
		updateStateRestarting:     "下载完成，正在关闭并替换原程序…",
		updateStateError:          "下载失败",
	}

	releaseURL := ""
	render := func(s updateSnapshot) {
		if closed.Load() || dlg.Handle() == 0 {
			return
		}
		if s.Version != "" {
			_ = versionLabel.SetText("目标版本：v" + s.Version)
		} else {
			_ = versionLabel.SetText("正在准备下载…")
		}
		pct := s.Percent
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		progress.SetValue(pct)
		total := "未知大小"
		if s.Total > 0 {
			total = formatBytesUI(s.Total)
		}
		_ = bytesLabel.SetText(fmt.Sprintf("%s / %s · %d%%", formatBytesUI(s.Downloaded), total, pct))
		if s.State == updateStateDownloading && s.Speed > 0 {
			_ = speedLabel.SetText(formatBytesUI(s.Speed) + "/s")
		} else {
			_ = speedLabel.SetText("")
		}
		status := s.Message
		if status == "" {
			status = stateText[s.State]
		}
		_ = statusLabel.SetText(status)
		hints := make([]string, 0, 3)
		if s.MirrorUsed {
			hints = append(hints, "已使用国内加速镜像下载")
		}
		if s.ChecksumVerified {
			hints = append(hints, "SHA-256 校验通过")
		}
		if s.SlowWarning {
			hints = append(hints, "当前下载速度较慢，将自动尝试国内镜像")
		}
		hintText := "更新期间请保持客户端运行；下载完成后会自动关闭客户端并启动新版本。"
		if s.State == updateStateRestarting {
			hintText = "即将自动关闭旧版本并重新打开，请稍候…"
		}
		if s.State == updateStateError {
			hintText = ""
			if s.ReleaseURL != "" {
				hintText = "可点击下方按钮打开 GitHub Releases 页面手动下载最新版本。"
			}
		}
		if len(hints) > 0 {
			hintText += "（" + strings.Join(hints, "，") + "）"
		}
		_ = hintLabel.SetText(hintText)
		releaseURL = s.ReleaseURL
		if releaseRow != nil {
			if releaseURL != "" {
				releaseRow.SetVisible(true)
				_ = releaseLabel.SetText(releaseURL)
				releaseBtn.SetEnabled(true)
			} else {
				releaseRow.SetVisible(false)
				releaseBtn.SetEnabled(false)
			}
		}
		if s.State == updateStateError {
			msg := s.Error
			if msg == "" {
				msg = "下载失败，请重试"
			}
			_ = errLabel.SetText("错误：" + msg)
			retryBtn.SetEnabled(true)
		} else {
			_ = errLabel.SetText("")
			retryBtn.SetEnabled(s.State == updateStateIdle)
		}
	}

	retryBtn.Clicked().Attach(func() {
		retryBtn.SetEnabled(false)
		if _, rerr := desktopUpdates.Retry(); rerr != nil {
			_ = errLabel.SetText("重试失败：" + rerr.Error())
			retryBtn.SetEnabled(true)
		}
	})
	closeBtn.Clicked().Attach(func() { dlg.Close(0) })
	releaseBtn.Clicked().Attach(func() {
		target := releaseURL
		if target == "" {
			target = githubClientReleaseURL
		}
		if err := openExternalURL(target); err != nil {
			showMessageBox(appTitle, "无法打开发布页："+err.Error())
		}
	})

	if snap, serr := desktopUpdates.Start(nil); serr != nil {
		render(updateSnapshot{State: updateStateError, Error: serr.Error(), Percent: -1})
	} else {
		render(snap)
	}

	// 非模态显示：主窗口在更新期间仍可正常移动、切换页面和最小化。
	dlg.Show()
	bringWindowToForeground(uintptr(dlg.Handle()))
	time.AfterFunc(120*time.Millisecond, func() {
		app.runOnUI(func() {
			if app.updateOpen && dlg.Handle() != 0 {
				bringWindowToForeground(uintptr(dlg.Handle()))
			}
		})
	})

	go func() {
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}
			if closed.Load() {
				return
			}
			snap := desktopUpdates.Snapshot()
			dlg.Synchronize(func() { render(snap) })
		}
	}()
}
