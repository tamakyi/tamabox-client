package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

var bootstrapPage = template.Must(template.New("bootstrap").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>狼的提问箱</title>
<link rel="icon" type="image/png" href="{{.Logo}}">
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#4b5563;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{text-align:center;padding:24px;max-width:560px}
img.logo{width:64px;height:64px;display:block;margin:0 auto 10px}
button{margin-top:12px;padding:8px 16px;border:1px solid #d1d5db;border-radius:4px;background:#fff;cursor:pointer}
a{color:#0e6fd0}
.links{margin-top:18px;font-size:13px}
.notice{margin-top:16px;padding:10px 12px;background:#eff6ff;border:1px solid #bfdbfe;border-radius:6px;font-size:13px;color:#1e3a8a}
</style>
</head>
<body><main>
<img class="logo" src="{{.Logo}}" alt="狼的提问箱">
<p id="msg">正在连接狼的提问箱…</p>
<form id="bootstrap" method="post" action="{{.Action}}">
<input type="hidden" name="token" value="{{.Token}}">
<input type="hidden" name="to" value="{{.Target}}">
<input type="hidden" name="recover" value="{{.Recover}}">
<noscript><button type="submit">继续</button></noscript>
</form>
<div id="error" hidden>
<p>无法连接到站点：</p>
<p><code>{{.Server}}</code></p>
<p id="error-text"></p>
<p><button type="button" id="retry">重试</button> <a href="{{.Recover}}">重新导入密钥</a></p>
</div>
<div id="version-notice" class="notice" hidden>
<span id="version-text"></span>
<a id="version-link" href="#" hidden>立即下载更新</a>
</div>
<p class="links"><a href="/profiles">切换站点 / 管理站点</a> · <a href="/import">添加站点</a></p>
<script>
(function () {
  var form = document.getElementById('bootstrap');
  var msg = document.getElementById('msg');
  var box = document.getElementById('error');
  var text = document.getElementById('error-text');
  function probe() {
    box.hidden = true;
    msg.hidden = false;
    msg.textContent = '正在连接狼的提问箱…';
    fetch('/api/probe', { method: 'POST' })
      .then(function (r) { return r.json(); })
      .then(function (data) {
        if (data.ok) { form.submit(); return; }
        msg.hidden = true;
        box.hidden = false;
        text.textContent = data.error || '网络不可用';
      })
      .catch(function () {
        msg.hidden = true;
        box.hidden = false;
        text.textContent = '本地引导服务异常，请重试或重新打开客户端。';
      });
  }
  document.getElementById('retry').addEventListener('click', probe);
  probe();
  fetch('/api/version', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: '{}' })
    .then(function (r) { return r.json(); })
    .then(function (d) {
      if (!d || !d.ok || (!d.update_available && !d.unsupported)) { return; }
      var box = document.getElementById('version-notice');
      var text = document.getElementById('version-text');
      var link = document.getElementById('version-link');
      box.hidden = false;
      text.textContent = d.unsupported
        ? ('当前客户端版本 ' + d.current + ' 已不再受支持，请升级到 ' + (d.latest || d.min) + '。')
        : ('发现新版本 ' + d.latest + '（当前 ' + d.current + '）。');
      if (d.download_url) {
        link.hidden = false;
        link.href = '#';
        link.onclick = function (e) {
          e.preventDefault();
          fetch('/api/update/start', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({version: d.latest, download_url: d.download_url, checksum_url: d.checksum_url || ''})
          }).then(function (r) { return r.json(); }).then(function (res) {
            if (res && res.ok) { window.location.href = '/update'; return; }
            alert((res && res.error) || '开始下载失败');
          }).catch(function () { alert('开始下载失败，请重试'); });
        };
      }
    })
    .catch(function () {});
})();
</script>
</main></body></html>`))

var importPage = template.Must(template.New("import").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>狼的提问箱</title>
<link rel="icon" type="image/png" href="{{.Logo}}">
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#374151;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{max-width:600px;width:calc(100% - 48px);padding:30px;background:#fff;border:1px solid #e5e7eb;border-radius:8px;line-height:1.7;margin:24px 0}
img.logo{width:56px;height:56px;display:block;margin:0 0 8px}
h1{font-size:20px;margin:0 0 10px}
h2{font-size:15px;margin:22px 0 8px;padding-top:16px;border-top:1px solid #e5e7eb}
p{margin:8px 0;font-size:14px}
.muted{color:#6b7280}
.alert{padding:10px 12px;border-radius:4px;background:#fef3c7;border:1px solid #fde68a;color:#92400e;font-size:13px;margin:12px 0}
.drop{margin-top:12px;padding:20px;border:1.5px dashed #cbd5e1;border-radius:6px;text-align:center;background:#f8fafc;transition:.15s}
.drop.over{border-color:#0e6fd0;background:#eff6ff}
label.btn,button.btn{display:inline-block;padding:8px 16px;border:1px solid #0e6fd0;border-radius:4px;background:#0e6fd0;color:#fff;cursor:pointer;font-size:14px}
input[type=file]{display:none}
.scan-form{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
.scan-form input{padding:8px 10px;border:1px solid #d1d5db;border-radius:4px;font-size:14px;flex:1;min-width:180px}
#scan-box{margin-top:14px;text-align:center}
#scan-box p{overflow-wrap:anywhere;word-break:break-all}
#scan-url{word-break:break-all}
#scan-qr{border:1px solid #e5e7eb;border-radius:6px;background:#fff;padding:6px}
#status,#scan-status{margin-top:12px;font-size:13px;min-height:20px}
.notice{margin-top:16px;padding:10px 12px;background:#eff6ff;border:1px solid #bfdbfe;border-radius:6px;font-size:13px;color:#1e3a8a}
a{color:#0e6fd0}
</style>
</head>
<body><main>
<img class="logo" src="{{.Logo}}" alt="狼的提问箱">
<h1>导入狼的提问箱客户端密钥</h1>
<p class="muted">首次使用可用两种方式登录：导入密钥文件（登录提问箱后台，在「防护设置 → 客户端登录」中导出，导出时需要验证当前密码），或用已登录过提问箱的手机浏览器扫码授权。密钥文件等同于登录凭据，导入后请删除下载目录里的 .tbkey 副本。</p>
{{if .Message}}<div class="alert">{{.Message}}</div>{{end}}
{{if .HasActive}}<p class="muted"><a href="/">返回当前站点</a> · <a href="/profiles">管理已保存站点</a></p>{{end}}
<h2>方式一：导入密钥文件</h2>
<div class="drop" id="drop">
<p>把密钥文件（<code>.tbkey</code>）拖到这里</p>
<label class="btn" for="keyfile">选择密钥文件</label>
<input type="file" id="keyfile" accept=".tbkey,.key,.json,application/json">
</div>
<p id="status"></p>
<h2>方式二：扫码授权登录</h2>
<p class="muted">填写站点地址并点击「扫码登录」，再用已登录过提问箱的手机浏览器扫描二维码，在手机上确认授权即可自动登录。</p>
<div class="scan-form">
  <input id="scan-server" type="url" placeholder="https://box.example.com" value="https://box.shiroko.one" autocomplete="off">
  <input id="scan-device" type="text" maxlength="50" placeholder="设备名称（可选）">
  <button type="button" class="btn" id="scan-start">扫码登录</button>
</div>
<div id="scan-box" hidden>
  <img id="scan-qr" alt="扫码登录二维码" width="220" height="220">
  <p id="scan-status">请使用已登录过提问箱的手机浏览器扫描二维码</p>
  <p class="muted">或在已登录提问箱的电脑浏览器中打开：<a id="scan-url" href="#" target="_blank"></a></p>
  <button type="button" class="btn" id="scan-restart" hidden>重新生成二维码</button>
</div>
<div id="version-notice" class="notice" hidden>
<span id="version-text"></span>
<a id="version-link" href="#" hidden>立即下载更新</a>
</div>
</main>
<script>
(function () {
  var input = document.getElementById('keyfile');
  var status = document.getElementById('status');
  var drop = document.getElementById('drop');
  function setStatus(text) { status.textContent = text; }
  function importFile(file) {
    if (!file) return;
    setStatus('正在导入…');
    file.text().then(function (text) {
      return fetch('/api/import', {
        method: 'POST',
        headers: { 'Content-Type': 'text/plain' },
        body: text
      });
    }).then(function (resp) {
      return resp.json().catch(function () { return { ok: false, error: '导入失败' }; });
    }).then(function (data) {
      if (data.ok) {
        setStatus('导入成功，正在登录…（请删除下载目录里的 .tbkey 副本）');
        window.location.href = '/';
      } else {
        setStatus(data.error || '导入失败');
        input.value = '';
      }
    }).catch(function () {
      setStatus('导入失败，请重试');
      input.value = '';
    });
  }
  input.addEventListener('change', function (e) { importFile(e.target.files[0]); });
  drop.addEventListener('dragover', function (e) { e.preventDefault(); drop.classList.add('over'); });
  drop.addEventListener('dragleave', function () { drop.classList.remove('over'); });
  drop.addEventListener('drop', function (e) {
    e.preventDefault();
    drop.classList.remove('over');
    importFile(e.dataTransfer.files[0]);
  });

  var scanBox = document.getElementById('scan-box');
  var scanImg = document.getElementById('scan-qr');
  var scanStatus = document.getElementById('scan-status');
  var scanUrl = document.getElementById('scan-url');
  var scanRestart = document.getElementById('scan-restart');
  var scanTimer = null;
  function postJSON(url, obj) {
    return fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(obj || {})
    }).then(function (r) { return r.json(); });
  }
  function stopPoll() {
    if (scanTimer) { clearInterval(scanTimer); scanTimer = null; }
  }
  function checkVersion(server) {
    if (!server) return;
    postJSON('/api/version', { server: server }).then(function (d) {
      if (!d || !d.ok || (!d.update_available && !d.unsupported)) { return; }
      var box = document.getElementById('version-notice');
      var text = document.getElementById('version-text');
      var link = document.getElementById('version-link');
      box.hidden = false;
      text.textContent = d.unsupported
        ? ('当前客户端版本 ' + d.current + ' 已不再受支持，请升级到 ' + (d.latest || d.min) + '。')
        : ('发现新版本 ' + d.latest + '（当前 ' + d.current + '）。');
      if (d.download_url) {
        link.hidden = false;
        link.href = '#';
        link.onclick = function (e) {
          e.preventDefault();
          fetch('/api/update/start', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({version: d.latest, download_url: d.download_url, checksum_url: d.checksum_url || ''})
          }).then(function (r) { return r.json(); }).then(function (res) {
            if (res && res.ok) { window.location.href = '/update'; return; }
            alert((res && res.error) || '开始下载失败');
          }).catch(function () { alert('开始下载失败，请重试'); });
        };
      }
    }).catch(function () {});
  }
  document.getElementById('scan-start').addEventListener('click', function () {
    var server = document.getElementById('scan-server').value.trim();
    var device = document.getElementById('scan-device').value.trim();
    if (!server) { scanStatus.textContent = '请先填写站点地址'; scanBox.hidden = false; return; }
    stopPoll();
    scanBox.hidden = false;
    scanRestart.hidden = true;
    scanImg.removeAttribute('src');
    scanStatus.textContent = '正在生成二维码…';
    checkVersion(server);
    postJSON('/api/scan/start', { server: server, device: device }).then(function (d) {
      if (!d.ok) {
        scanStatus.textContent = d.error || '生成二维码失败';
        scanRestart.hidden = false;
        return;
      }
      scanImg.src = 'data:image/png;base64,' + d.qr_png;
      scanUrl.textContent = d.url;
      scanUrl.href = d.url;
      scanStatus.textContent = '请使用已登录过提问箱的手机浏览器扫码，并在手机上确认授权（' + Math.max(1, Math.round((d.expires_in || 180) / 60)) + ' 分钟内有效）';
      var deadline = Date.now() + (d.expires_in || 180) * 1000;
      scanTimer = setInterval(function () {
        if (Date.now() > deadline) {
          stopPoll();
          scanStatus.textContent = '二维码已过期，请点击重新生成';
          scanRestart.hidden = false;
          return;
        }
        postJSON('/api/scan/poll', {}).then(function (r) {
          if (!r.ok) { scanStatus.textContent = r.error || '网络异常，正在重试…'; return; }
          if (r.status === 'pending') return;
          stopPoll();
          if (r.status === 'approved') {
            scanStatus.textContent = '授权成功，正在登录…';
            window.location.href = '/';
            return;
          }
          var msgs = {
            rejected: '已拒绝授权，请重新生成二维码',
            expired: '二维码已过期，请重新生成',
            consumed: '该二维码已被使用，请重新生成',
            invalid: '授权请求无效，请重新生成'
          };
          scanStatus.textContent = msgs[r.status] || '授权未完成，请重新生成二维码';
          scanRestart.hidden = false;
        }).catch(function () { scanStatus.textContent = '网络异常，正在重试…'; });
      }, 2000);
    }).catch(function () {
      scanStatus.textContent = '无法连接本地服务，请重试';
      scanRestart.hidden = false;
    });
  });
  scanRestart.addEventListener('click', function () {
    document.getElementById('scan-start').click();
  });
  checkVersion(document.getElementById('scan-server').value.trim());
})();
</script>
</body></html>`))

type profileRowView struct {
	ID     string
	Device string
	Server string
	Active bool
}

var profilesPage = template.Must(template.New("profiles").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>狼的提问箱</title>
<link rel="icon" type="image/png" href="{{.Logo}}">
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#374151;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{max-width:600px;width:calc(100% - 48px);padding:30px;background:#fff;border:1px solid #e5e7eb;border-radius:8px;line-height:1.7;margin:24px 0}
img.logo{width:56px;height:56px;display:block;margin:0 0 8px}
h1{font-size:20px;margin:0 0 10px}
p{margin:8px 0;font-size:14px}
.muted{color:#6b7280;font-size:13px}
ul{list-style:none;padding:0;margin:12px 0}
li{padding:12px;border:1px solid #e5e7eb;border-radius:6px;margin-bottom:10px;display:flex;justify-content:space-between;gap:12px;align-items:center;flex-wrap:wrap}
li.active{border-color:#0e6fd0;background:#eff6ff}
.badge{display:inline-block;padding:1px 8px;border-radius:10px;background:#0e6fd0;color:#fff;font-size:12px}
button{padding:6px 12px;border:1px solid #d1d5db;border-radius:4px;background:#fff;cursor:pointer;font-size:13px}
button.primary{border-color:#0e6fd0;background:#0e6fd0;color:#fff}
button.danger{color:#b91c1c;border-color:#fca5a5}
a{color:#0e6fd0}
.alert{padding:10px 12px;border-radius:4px;background:#fef3c7;border:1px solid #fde68a;color:#92400e;font-size:13px;margin:12px 0}
</style>
</head>
<body><main>
<img class="logo" src="{{.Logo}}" alt="狼的提问箱">
<h1>站点管理</h1>
{{if .Message}}<div class="alert">{{.Message}}</div>{{end}}
{{if .Profiles}}
<ul>
{{range .Profiles}}
<li class="{{if .Active}}active{{end}}">
  <div>
    <div><strong>{{ .Device }}</strong>{{ if .Active }} <span class="badge">当前</span>{{ end }}</div>
    <div class="muted">{{ .Server }}</div>
  </div>
  <div>
    {{if not .Active}}<button type="button" data-action="activate" data-id="{{ .ID }}">切换</button>{{ end }}
    <button type="button" class="danger" data-action="delete" data-id="{{ .ID }}">删除</button>
  </div>
</li>
{{end}}
</ul>
{{else}}
<p class="muted">还没有保存的站点。</p>
{{end}}
<p><a href="/import">添加站点（导入密钥或扫码登录）</a> · <a href="/">返回</a></p>
</main>
<script>
(function () {
  function postJSON(url, obj) {
    return fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(obj || {})
    }).then(function (r) { return r.json(); });
  }
  document.addEventListener('click', function (e) {
    var btn = e.target;
    if (!btn || !btn.getAttribute) { return; }
    var action = btn.getAttribute('data-action');
    if (!action) { return; }
    var id = btn.getAttribute('data-id');
    postJSON(action === 'activate' ? '/api/profiles/activate' : '/api/profiles/delete', { id: id })
      .then(function (d) {
        if (!d.ok) { alert(d.error || '操作失败'); return; }
        if (action === 'delete' && d.empty) { window.location.href = '/'; return; }
        window.location.reload();
      })
      .catch(function () { alert('操作失败，请重试'); });
  });
})();
</script>
</body></html>`))

type bootstrapData struct {
	Action  string
	Token   string
	Target  string
	Recover string
	Server  string
	Logo    template.URL
}

func renderBootstrapHTML(key *keyFile, recoverURL string) (string, error) {
	var buf bytes.Buffer
	data := bootstrapData{
		Action:  key.Server + "/api/v1/client/session",
		Token:   key.Token,
		Target:  key.Target,
		Recover: recoverURL,
		Server:  key.Server,
		Logo:    logoDataURI,
	}
	if err := bootstrapPage.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func renderImportHTML(message string, hasActive bool) (string, error) {
	var buf bytes.Buffer
	if err := importPage.Execute(&buf, struct {
		Message   string
		HasActive bool
		Logo      template.URL
	}{Message: message, HasActive: hasActive, Logo: logoDataURI}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func renderProfilesHTML(profiles []*keyFile, activeID, message string) (string, error) {
	rows := make([]profileRowView, 0, len(profiles))
	for _, p := range profiles {
		rows = append(rows, profileRowView{
			ID:     p.ID,
			Device: p.Device,
			Server: p.Server,
			Active: p.ID == activeID,
		})
	}
	var buf bytes.Buffer
	if err := profilesPage.Execute(&buf, struct {
		Profiles []profileRowView
		Message  string
		Logo     template.URL
	}{Profiles: rows, Message: message, Logo: logoDataURI}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func sameLocalOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "http://"+r.Host
}

// localHostGuard 只接受回环 Host（127.0.0.1 或 localhost 加实际监听端口）。
// 挡住 DNS rebinding：攻击者域名解析到 127.0.0.1 时 Host 仍是攻击者域名，
// 不校验就能读取引导页里的长期密钥或覆盖本地 key 文件。
func localHostGuard(next http.Handler, boundAddr string) http.Handler {
	port := boundAddr
	if i := strings.LastIndex(boundAddr, ":"); i >= 0 {
		port = boundAddr[i+1:]
	}
	allowed := map[string]bool{
		strings.ToLower(boundAddr): true,
		"localhost:" + port:        true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[strings.ToLower(r.Host)] {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		// 这里不能用 no-referrer / same-origin：Chromium/WebView2 在它们抑制跨域
		// Referer 时，会把跨域表单提交的 Origin 头改写成 "null"，导致站点
		// /api/v1/client/session 拒绝本机引导页（提示「客户端来源不被允许」）。
		// strict-origin-when-cross-origin 只向站点暴露本机回环 Origin，不泄露
		// 页面路径，同时保留真实的 http://127.0.0.1:<port> Origin 供站点校验。
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func newResetNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeImportError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}{false, message})
}

// defaultScanDevice 扫码登录时未填写设备名则使用主机名，便于箱主在已授权设备里辨认。
func defaultScanDevice() string {
	host, err := os.Hostname()
	if err != nil {
		return "狼的提问箱客户端"
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "狼的提问箱客户端"
	}
	if rs := []rune(host); len(rs) > 50 {
		host = string(rs[:50])
	}
	return host
}

func startLocalServer(keyPath string) (string, func(), error) {
	return startLocalServerWithManager(newProfileManager(keyPath))
}

// startLocalServerWithManager 允许调用方复用同一个 profileManager（例如后台通知轮询），
// 使密钥失效重置在本地服务与轮询器之间共享同一份内存状态。
func startLocalServerWithManager(manager *profileManager) (string, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	nonce, err := newResetNonce()
	if err != nil {
		_ = ln.Close()
		return "", nil, err
	}
	origin := "http://" + ln.Addr().String()
	resetPath := clientResetPathPrefix + nonce
	recoverURL := origin + resetPath

	renderPage := func(w http.ResponseWriter, page string, err error) {
		if err != nil {
			http.Error(w, "render error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}

	mux := http.NewServeMux()
	registerUpdateRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		key, message := manager.Active()
		if key != nil {
			page, err := renderBootstrapHTML(key, recoverURL)
			renderPage(w, page, err)
			return
		}
		page, err := renderImportHTML(message, false)
		renderPage(w, page, err)
	})
	mux.HandleFunc("/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		key, message := manager.Active()
		page, err := renderImportHTML(message, key != nil)
		renderPage(w, page, err)
	})
	mux.HandleFunc("/profiles", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		profiles, activeID := manager.Profiles()
		_, message := manager.Active()
		page, err := renderProfilesHTML(profiles, activeID, message)
		renderPage(w, page, err)
	})
	mux.HandleFunc(resetPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := manager.ResetActive(); err != nil {
			http.Error(w, "reset failed", http.StatusInternalServerError)
			return
		}
		if key, _ := manager.Active(); key == nil {
			notifyDesktop(appTitle, "客户端密钥已失效，请重新导入密钥或扫码登录。")
		} else {
			notifyDesktop(appTitle, "当前站点登录已失效，已切换到其他站点。")
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("/api/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
		if err != nil {
			writeImportError(w, http.StatusBadRequest, "密钥文件过大")
			return
		}
		key, err := parseKeyFile(body)
		if err != nil {
			writeImportError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := manager.AddProfile(key); err != nil {
			writeImportError(w, http.StatusInternalServerError, "保存密钥文件失败："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
		}{true})
	})
	mux.HandleFunc("/api/profiles/activate", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" {
			writeImportError(w, http.StatusBadRequest, "请求格式错误")
			return
		}
		if err := manager.Activate(req.ID); err != nil {
			writeImportError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
		}{true})
	})
	mux.HandleFunc("/api/profiles/delete", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" {
			writeImportError(w, http.StatusBadRequest, "请求格式错误")
			return
		}
		if err := manager.Delete(req.ID); err != nil {
			writeImportError(w, http.StatusBadRequest, err.Error())
			return
		}
		profiles, _ := manager.Profiles()
		writeJSON(w, http.StatusOK, struct {
			OK    bool `json:"ok"`
			Empty bool `json:"empty"`
		}{true, len(profiles) == 0})
	})
	// /api/probe 在真正提交密钥前探测站点可达性，失败时引导页展示明确错误与重试入口。
	mux.HandleFunc("/api/probe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		key, _ := manager.Active()
		if key == nil {
			writeImportError(w, http.StatusBadRequest, "缺少客户端密钥")
			return
		}
		if err := probeClientServer(r.Context(), key.Server); err != nil {
			writeImportError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
		}{true})
	})
	mux.HandleFunc("/api/scan/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		var req struct {
			Server string `json:"server"`
			Device string `json:"device"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil {
			writeImportError(w, http.StatusBadRequest, "请求格式错误")
			return
		}
		server, err := validateServerURL(req.Server)
		if err != nil {
			writeImportError(w, http.StatusBadRequest, "站点地址必须以 https:// 开头（仅本机回环地址允许 http）")
			return
		}
		device := strings.TrimSpace(req.Device)
		if device == "" {
			device = defaultScanDevice()
		}
		res, err := startScan(r.Context(), server, device)
		if err != nil {
			writeImportError(w, http.StatusBadGateway, err.Error())
			return
		}
		manager.SetScan(&scanSession{
			Server:    server,
			Device:    device,
			Code:      res.Code,
			URL:       res.URL,
			ExpiresAt: time.Now().Add(time.Duration(res.ExpiresIn) * time.Second),
		})
		writeJSON(w, http.StatusOK, struct {
			OK        bool   `json:"ok"`
			Code      string `json:"code"`
			URL       string `json:"url"`
			QRPng     string `json:"qr_png"`
			ExpiresIn int    `json:"expires_in"`
		}{true, res.Code, res.URL, res.QRPng, res.ExpiresIn})
	})
	mux.HandleFunc("/api/scan/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		scan := manager.PendingScan()
		if scan == nil {
			writeImportError(w, http.StatusBadRequest, "没有待确认的扫码请求")
			return
		}
		status, key, err := pollScan(r.Context(), scan.Server, scan.Code)
		if err != nil {
			writeImportError(w, http.StatusBadGateway, "网络异常，正在重试…")
			return
		}
		switch status {
		case "pending":
			writeJSON(w, http.StatusOK, struct {
				OK     bool   `json:"ok"`
				Status string `json:"status"`
			}{true, status})
		case "approved":
			if key == nil {
				writeImportError(w, http.StatusBadGateway, "站点未返回客户端密钥")
				return
			}
			if key.Server == "" {
				key.Server = scan.Server
			}
			if err := manager.AddProfile(key); err != nil {
				writeImportError(w, http.StatusInternalServerError, "保存密钥失败："+err.Error())
				return
			}
			manager.ClearScan()
			writeJSON(w, http.StatusOK, struct {
				OK     bool   `json:"ok"`
				Status string `json:"status"`
			}{true, "approved"})
		default:
			manager.ClearScan()
			writeJSON(w, http.StatusOK, struct {
				OK     bool   `json:"ok"`
				Status string `json:"status"`
			}{true, status})
		}
	})
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		var req struct {
			Server string `json:"server"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		server := strings.TrimSpace(req.Server)
		if server == "" {
			if key, _ := manager.Active(); key != nil {
				server = key.Server
			}
		}
		if server != "" {
			validated, err := validateServerURL(server)
			if err != nil {
				writeImportError(w, http.StatusBadRequest, "站点地址无效")
				return
			}
			server = validated
		}
		st, err := fetchVersionStatus(r.Context(), server)
		if err != nil {
			writeImportError(w, http.StatusBadGateway, "无法检查更新")
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
			*clientVersionStatus
		}{true, st})
	})

	srv := &http.Server{
		Handler:           localHostGuard(mux, ln.Addr().String()),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return origin + "/", stop, nil
}

const clientResetPathPrefix = "/reset-key/"

// probeClientServer 探测站点是否可达：GET /healthz，5 秒超时。
func probeClientServer(ctx context.Context, server string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/healthz", nil)
	if err != nil {
		return errors.New("站点地址无效")
	}
	setClientHeaders(req)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("站点返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
