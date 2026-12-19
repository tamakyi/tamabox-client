package main

import (
	"bytes"
	"html/template"
)

var updatePage = template.Must(template.New("update").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>狼的提问箱</title>
<link rel="icon" type="image/png" href="{{.Logo}}">
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#374151;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{max-width:520px;width:calc(100% - 48px);padding:30px;background:#fff;border:1px solid #e5e7eb;border-radius:8px;line-height:1.6;margin:24px 0}
img.logo{width:56px;height:56px;display:block;margin:0 0 8px}
h1{font-size:20px;margin:0 0 6px}
.ver{color:#6b7280;font-size:13px;margin-bottom:18px;min-height:20px}
.bar{height:10px;background:#e5e7eb;border-radius:999px;overflow:hidden}
.fill{height:100%;width:0%;background:#0e6fd0;border-radius:999px;transition:width .2s ease}
.meta{display:flex;justify-content:space-between;gap:12px;margin-top:10px;font-size:13px;color:#6b7280;flex-wrap:wrap}
.status{margin-top:12px;font-size:14px;min-height:22px}
.hint{font-size:12px;color:#6b7280;margin-top:8px}
.err{margin-top:14px;padding:10px 12px;border-radius:6px;background:#fef2f2;border:1px solid #fecaca;color:#991b1b;font-size:13px;display:none}
.actions{display:none;align-items:center;gap:14px;margin-top:16px}
button{padding:8px 16px;border:1px solid #0e6fd0;border-radius:4px;background:#0e6fd0;color:#fff;font-size:14px;cursor:pointer}
button:disabled{opacity:.5;cursor:default}
a{color:#0e6fd0}
</style>
</head>
<body><main>
<img class="logo" src="{{.Logo}}" alt="狼的提问箱">
<h1>正在更新狼的提问箱</h1>
<div class="ver" id="ver">正在准备下载…</div>
<div class="bar"><div class="fill" id="fill"></div></div>
<div class="meta"><span id="pct">0%</span><span id="bytes">0 B</span><span id="speed"></span></div>
<div class="status" id="status">正在连接下载服务器…</div>
<div class="hint" id="hint">更新期间请保持客户端运行；下载完成后会自动关闭客户端并启动新版本。</div>
<div class="err" id="err"></div>
<div class="actions" id="actions">
<button type="button" id="retry">重试下载</button>
<a href="/">返回</a>
</div>
</main>
<script>
(function () {
  var $ = function (id) { return document.getElementById(id); };
  var states = {
    idle: '等待开始下载…',
    connecting: '正在连接下载服务器…',
    downloading: '正在下载更新…',
    switching_mirror: '正在使用国内加速镜像重试…',
    verifying: '正在校验安装包…',
    restarting: '下载完成，正在关闭并替换原程序…',
    error: '下载失败'
  };
  function fmtBytes(n) {
    if (typeof n !== 'number' || n < 0) { return '未知大小'; }
    var units = ['B', 'KB', 'MB', 'GB'];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return (i === 0 ? Math.round(n) : n.toFixed(1)) + ' ' + units[i];
  }
  function render(d) {
    if (!d) { return; }
    var st = d.state || 'idle';
    var pct = typeof d.percent === 'number' ? d.percent : -1;
    $('ver').textContent = d.version ? ('目标版本：v' + d.version) : '正在准备下载…';
    $('fill').style.width = (pct >= 0 ? Math.max(0, Math.min(100, pct)) : 0) + '%';
    $('pct').textContent = pct >= 0 ? pct + '%' : '';
    $('bytes').textContent = fmtBytes(d.downloaded || 0) + ' / ' + (d.total > 0 ? fmtBytes(d.total) : '未知大小');
    $('speed').textContent = (st === 'downloading' && d.speed > 0) ? fmtBytes(d.speed) + '/s' : '';
    $('status').textContent = d.message || states[st] || '';
    var hints = [];
    if (d.mirror_used) { hints.push('已使用国内加速镜像下载'); }
    if (d.checksum_verified) { hints.push('SHA-256 校验通过'); }
    if (d.slow_warning) { hints.push('当前下载速度较慢，将自动尝试国内镜像'); }
    if (st !== 'restarting' && st !== 'error') {
      $('hint').textContent = '更新期间请保持客户端运行；下载完成后会自动关闭客户端并启动新版本。' + (hints.length ? '（' + hints.join('，') + '）' : '');
    } else if (st === 'restarting') {
      $('hint').textContent = '即将自动关闭旧版本并重新打开，请稍候…' + (hints.length ? '（' + hints.join('，') + '）' : '');
    }
    if (st === 'error') {
      $('err').style.display = 'block';
      $('err').textContent = d.error || '下载失败，请重试';
      $('actions').style.display = 'flex';
      $('hint').textContent = '';
    } else {
      $('err').style.display = 'none';
      $('actions').style.display = (st === 'idle') ? 'flex' : 'none';
    }
  }
  function request(url, body) {
    return fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {})
    }).then(function (r) { return r.json(); });
  }
  function handle(resp) {
    if (resp && resp.ok && resp.update) {
      render(resp.update);
      return;
    }
    render({ state: 'error', error: (resp && resp.error) || '操作失败' });
  }
  function poll() {
    fetch('/api/update/state').then(function (r) { return r.json(); }).then(render).catch(function () {});
  }
  $('retry').addEventListener('click', function () {
    $('actions').style.display = 'none';
    request('/api/update/retry', {}).then(handle).catch(function () {
      render({ state: 'error', error: '本地服务异常，请重试' });
    });
  });
  request('/api/update/start', {}).then(handle).catch(function () {
    render({ state: 'error', error: '本地服务异常，请重试' });
  });
  setInterval(poll, 500);
})();
</script>
</body></html>`))

func renderUpdateHTML() (string, error) {
	var buf bytes.Buffer
	if err := updatePage.Execute(&buf, struct {
		Logo template.URL
	}{Logo: logoDataURI}); err != nil {
		return "", err
	}
	return buf.String(), nil
}
