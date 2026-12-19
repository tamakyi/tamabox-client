# 狼的提问箱 · 桌面客户端

基于 WebView2 的 Windows 桌面客户端，把 [TamaBox 提问箱](https://github.com/tamakyi/TamaBox) 的箱主后台装进一个独立窗口：常驻托盘、新提问系统通知、多站点管理，不必每次开浏览器登录。

## 下载

始终获取最新正式版（固定直链，自动指向最新 Release）：

- 安装包：`https://github.com/tamakyi/tamabox-client/releases/latest/download/tamabox-client-latest.exe`
- SHA-256 校验：同目录下 `tamabox-client-latest.exe.sha256`，下载后用 `certutil -hashfile tamabox-client-latest.exe SHA256` 对比。

客户端内的更新提示链接由服务端 `[client] download_url` 配置，也可指向该直链。

## 功能

- **免密常驻登录**：用长期设备密钥换取会话，密钥有效期与撤销由网站箱主后台控制。
- **两种登录方式**：导入箱主后台导出的 `.tbkey` 密钥文件，或在已登录的浏览器/手机上扫码授权。
- **新提问通知**：后台每 10 秒轮询一次，有新提问弹系统通知，点击可跳转到对应题目；窗口最小化/关闭后隐藏到托盘，轮询照常运行。
- **多站点管理**：可保存多个箱主站点的密钥并随时切换；密钥被撤销或过期时自动清理并提示重新导入。
- **检查更新**：直接读取 GitHub Release 最新版本（失败时回退站点接口，站点可补充最低版本要求）；启动后自动检查一次，发现更新用托盘气泡提醒（同一版本只提醒一次）；托盘右键「检查更新」可随时手动检查。
- **内置自动更新**：点击更新提示或版本通知后打开内置下载页，展示进度与速度；直连较慢或失败时自动依次尝试内置国内加速镜像并强制校验 SHA-256，下载完成后自动关闭旧版、替换程序并重启。
- **托盘菜单**：显示/隐藏窗口、切换/添加站点、检查更新、退出；退出时可询问是否创建桌面快捷方式。

## 内置静态资源

客户端随包内置一份 TamaBox `/static` 基线资源（`baseline/`，版本见 `baseline/version.txt`），启动后还会通过站点 `/api/v1/client/version` 与 `/static/manifest.json` 增量同步当前版本的静态资源到本地缓存目录（按版本号与清单摘要分目录，校验 SHA-256，保留旧版本）。页面请求的 `?v=` 与本地版本一致且文件存在时由本地直接返回，版本不一致、文件缺失或拦截初始化失败时自动回源，不影响正常使用。服务端升级 `StaticVersion` 后客户端会自动拉取变化文件，无需重新打包基线（内置基线可在发版时顺手刷新）。

## 用法

1. 首次启动显示导入页：在网站后台「防护设置 → 客户端登录」导出 `.tbkey`，拖入窗口或选择文件；也可填站点地址后扫码登录。
2. 登录成功后进入箱主后台，与普通网页操作一致。关闭窗口会隐藏到托盘，右键托盘图标可退出。
3. 命令行可选参数：
   - `-key <路径>`：指定密钥文件（默认 `client.key`，位于系统配置目录下的 `TamaBox` 文件夹，Windows 通常为 `%APPDATA%\TamaBox\client.key`）。
   - `-debug`：开启 WebView 调试模式。
   - `-version`：打印版本号后退出。

密钥文件等同于登录凭据，导入后请删除下载目录里的 `.tbkey` 副本。同一用户会话只能运行一个实例，重复启动会唤醒已有窗口。

## 注意事项

- 仅支持 **Windows**，依赖 **WebView2 运行时**（多数 Win10/11 已预装；若缺失，启动页会给出提示）。
- 密钥文件在 Windows 上用 DPAPI 加密后落盘，与当前 Windows 用户绑定，复制到其他机器/账号无法解密。
- 站点地址写进密钥文件：非回环地址必须是 `https`，避免密钥明文传输；本机调试地址（`127.0.0.1` / `localhost`）允许 `http`。
- 密钥有效期（默认 365 天）与活跃设备上限（默认 10）由网站服务端配置决定；在后台撤销设备后，客户端下一次请求即失效。
- 通知轮询以“当前激活站点”为准；切换到其他站点后，只对新的激活站点提醒。

## 编译

需要 Go 1.22+ 和可用的 C 编译器（WebView2 绑定走 CGO，Windows 上即 MinGW/gcc，需能在 `PATH` 中找到 `gcc`），在仓库根目录执行：

```bash
go build -o tamabox-client.exe .
```

发布版建议隐藏控制台窗口并注入版本号：

```bash
go build -ldflags "-H windowsgui -X main.clientVersion=1.0.0" -o tamabox-client.exe .
```

交叉编译（如在 Linux/macOS 上构建 Windows 版）需要 MinGW 工具链提供 CGO 编译器，例如：

```bash
CC=x86_64-w64-mingw32-gcc GOOS=windows GOARCH=amd64 CGO_ENABLED=1 \
  go build -ldflags "-H windowsgui -X main.clientVersion=1.0.0" -o tamabox-client.exe .
```

图标资源通过 `app.rc` / `rsrc_windows_amd64.syso` 嵌入；重新生成图标后需同步更新 `.syso`，否则发布包仍是旧图标。
