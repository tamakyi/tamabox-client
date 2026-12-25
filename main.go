package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	appTitle         = "狼的提问箱"
	defaultWindowW   = 1120
	defaultWindowH   = 780
	clientKeyVersion = 1
)

// clientVersion 客户端版本号，可通过 -ldflags "-X main.clientVersion=x.y.z" 覆盖；
// 启动时与站点 /api/v1/client/version 比较，提示更新或最低版本要求。
var clientVersion = "1.0.5.5"

// currentClientVersion 统一去掉构建标签可能带上的 v/V 前缀，避免界面出现
// 「当前版本 v1.0.5.5、最新版 1.0.5.5」这种格式不一致。
func currentClientVersion() string {
	v := strings.TrimSpace(clientVersion)
	for len(v) > 0 && (v[0] == 'v' || v[0] == 'V') {
		v = v[1:]
	}
	if v == "" {
		return "dev"
	}
	return v
}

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

type trayHandle interface {
	Close()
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
	debug := flag.Bool("debug", false, "兼容旧参数；原生界面不需要调试模式")
	showVersion := flag.Bool("version", false, "打印客户端版本号后退出")
	flag.Parse()

	if *showVersion {
		fmt.Fprintf(os.Stdout, "狼的提问箱客户端 %s\n", currentClientVersion())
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
