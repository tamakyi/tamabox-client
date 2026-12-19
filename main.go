package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	webview "github.com/webview/webview_go"
)

const (
	appTitle         = "狼的提问箱"
	defaultWindowW   = 1120
	defaultWindowH   = 780
	clientKeyVersion = 1
)

// clientVersion 客户端版本号，可通过 -ldflags "-X main.clientVersion=x.y.z" 覆盖；
// 启动时与站点 /api/v1/client/version 比较，提示更新或最低版本要求。
var clientVersion = "1.0.0"

const singleInstanceMutexName = `Local\TamaBoxDesktopClient`

type keyFile struct {
	Version int    `json:"version"`
	ID      string `json:"id,omitempty"`
	Server  string `json:"server"`
	Token   string `json:"token"`
	Device  string `json:"device,omitempty"`
	Target  string `json:"target,omitempty"`
}

func defaultKeyPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return "client.key"
	}
	return filepath.Join(dir, "TamaBox", "client.key")
}

func parseKeyFile(data []byte) (*keyFile, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var k keyFile
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, errors.New("密钥文件不是有效的 JSON")
	}
	k.Server = strings.TrimRight(strings.TrimSpace(k.Server), "/")
	k.Token = strings.TrimSpace(k.Token)
	k.Target = strings.TrimSpace(k.Target)
	if k.Version != clientKeyVersion {
		return nil, fmt.Errorf("不支持的密钥文件版本：%d", k.Version)
	}
	server, err := validateServerURL(k.Server)
	if err != nil {
		return nil, err
	}
	k.Server = server
	if k.Token == "" {
		return nil, errors.New("密钥文件缺少 token")
	}
	if k.Target != "" && (!strings.HasPrefix(k.Target, "/") || strings.HasPrefix(k.Target, "//")) {
		return nil, errors.New("密钥文件中的 target 必须是站内绝对路径")
	}
	return &k, nil
}

// validateServerURL 只接受干净的 http(s) 地址；非回环地址必须用 https，
// 避免密钥在网络上明文传输。拒绝 userinfo、query、fragment。
func validateServerURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("密钥文件缺少有效的 server 地址")
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := strings.ToLower(u.Hostname())
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return "", errors.New("密钥文件中的 server 必须使用 https（仅本机回环地址允许 http）")
		}
	default:
		return "", errors.New("密钥文件中的 server 必须使用 https（仅本机回环地址允许 http）")
	}
	return raw, nil
}

func errorPageHTML(message string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>狼的提问箱</title>
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#374151;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{max-width:560px;padding:32px;background:#fff;border:1px solid #e5e7eb;border-radius:6px;line-height:1.7}
img.logo{width:64px;height:64px;display:block;margin:0 0 12px}
h1{font-size:20px;margin:0 0 12px}
p{margin:8px 0}
</style>
</head>
<body><main><img class="logo" src="%s" alt="狼的提问箱"><h1>狼的提问箱客户端无法启动</h1><p>%s</p>
<p>请重新打开客户端；若问题持续，请检查本机 WebView2 运行库是否可用。</p>
</main></body></html>`, logoDataURI, html.EscapeString(message))
}

// externalLinksJS 注入到每个页面：跨域链接与 target=_blank 链接交给系统默认浏览器打开，
// 同时把窗口尺寸变化上报给 Go 侧持久化（记住窗口大小）。
const externalLinksJS = `(function () {
  window.__tbDesktopClient = true;
  if (window.__tbClientHook) { return; }
  window.__tbClientHook = true;
  function openExt(href) {
    try {
      var p = window.tbOpenExternal(href);
      if (p && p.catch) { p.catch(function () {}); }
    } catch (e) {}
  }
  document.addEventListener('click', function (e) {
    var el = e.target;
    while (el && el !== document && !(el.tagName === 'A')) { el = el.parentNode; }
    if (!el || el.tagName !== 'A') { return; }
    var href = el.getAttribute('href') || '';
    if (!href || href.charAt(0) === '#') { return; }
    if (el.getAttribute('download') !== null) { return; }
    var abs;
    try { abs = new URL(el.href, location.href); } catch (err) { return; }
    var scheme = abs.protocol;
    if (scheme !== 'http:' && scheme !== 'https:' && scheme !== 'mailto:') { return; }
    var isExternal = scheme === 'mailto:' || abs.origin !== location.origin;
    if (el.target === '_blank' || isExternal) {
      e.preventDefault();
      e.stopPropagation();
      openExt(abs.href);
    }
  }, true);
  var timer = null;
  function reportSize() {
    if (timer) { clearTimeout(timer); }
    timer = setTimeout(function () {
      try {
        var p = window.tbSaveWindowSize(window.outerWidth || 0, window.outerHeight || 0);
        if (p && p.catch) { p.catch(function () {}); }
      } catch (e) {}
    }, 500);
  }
  window.addEventListener('resize', reportSize);
  window.addEventListener('load', reportSize);
})();`

type trayHandle interface {
	Close()
}

func runGUI(debug bool, keyPath string) {
	cleanupUpdateCache()
	_ = prepareBaselineAssets()
	if base, err := assetCacheBaseDir(); err == nil {
		loadCachedAssetBundles(base)
	}
	w := webview.New(debug)
	installLocalAssetInterceptor(w)
	defer w.Destroy()
	w.SetTitle(appTitle)
	winPath := windowConfigPath(keyPath)
	width, height := loadWindowSize(winPath)
	w.SetSize(width, height, webview.HintNone)

	manager := newProfileManager(keyPath)
	localURL, stop, err := startLocalServerWithManager(manager)
	if err != nil {
		w.SetHtml(errorPageHTML("启动本地引导服务失败：" + err.Error()))
		w.Run()
		return
	}
	defer stop()

	// 绑定必须先于 Init：Bind 内部会向页面注入调用桩，Init 脚本中才能直接引用这两个函数。
	_ = w.Bind("tbOpenExternal", func(raw string) error {
		return openExternalURL(raw)
	})
	_ = w.Bind("tbSaveWindowSize", func(width, height int) error {
		return saveWindowSize(winPath, width, height)
	})
	w.Init(externalLinksJS)

	// 托盘与系统通知：关闭/最小化改为隐藏到托盘，托盘菜单可随时进入站点管理与添加站点页。
	checker := newUpdateChecker(manager)
	hwnd := uintptr(w.Window())
	desktopUpdates.SetUI(localURL, func(page string) {
		w.Dispatch(func() {
			if hwnd != 0 {
				showWindowForeground(hwnd)
			}
			w.Navigate(page)
		})
	}, func() {
		w.Terminate()
	})
	if hwnd != 0 {
		if tray, err := StartDesktopTray(hwnd, localURL, func(target string) {
			w.Navigate(target)
		}, func() {
			maybeOfferDesktopShortcut(keyPath, hwnd)
			w.Terminate()
		}, func() {
			maybeOfferDesktopShortcut(keyPath, hwnd)
		}, checker.CheckManual); err == nil && tray != nil {
			defer tray.Close()
		}
	}
	// 轮询站点新提问：即使窗口已隐藏到托盘也照常运行，并通过系统通知气泡提醒。
	poller := startNotificationPoller(manager)
	defer poller.Stop()
	startStartupUpdateCheck(manager, keyPath)
	assetSyncer := startStaticAssetSyncer(manager)
	defer assetSyncer.Stop()

	w.Navigate(localURL)
	w.Run()
}

// shouldReleaseSingleInstance 仅在成功创建互斥量且本进程是首个实例时返回 true。
// 已有实例时 acquireSingleInstance 返回 nil release，此时 defer 会 panic，必须跳过。
func shouldReleaseSingleInstance(release func(), already bool, err error) bool {
	return err == nil && !already && release != nil
}

func main() {
	if maybeApplyUpdate(os.Args[1:]) {
		return
	}
	keyPath := flag.String("key", defaultKeyPath(), "客户端密钥文件路径（默认自动使用已导入的密钥）")
	debug := flag.Bool("debug", false, "开启 WebView 调试模式")
	showVersion := flag.Bool("version", false, "打印客户端版本号后退出")
	flag.Parse()

	if *showVersion {
		fmt.Fprintf(os.Stdout, "狼的提问箱客户端 %s\n", clientVersion)
		return
	}

	release, already, err := acquireSingleInstance(singleInstanceMutexName)
	if shouldReleaseSingleInstance(release, already, err) {
		defer release()
	}
	if already {
		if !showExistingInstanceWindow() {
			showMessageBox(appTitle, "狼的提问箱客户端已在运行。\n请切换到已打开的窗口。")
		}
		return
	}

	runGUI(*debug, *keyPath)
}
