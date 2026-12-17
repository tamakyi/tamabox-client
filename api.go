package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func clientHTTP() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

func setClientHeaders(req *http.Request) {
	req.Header.Set("User-Agent", "TamaBoxClient/"+clientVersion)
}

type scanStartResult struct {
	Code      string `json:"code"`
	URL       string `json:"url"`
	QRPng     string `json:"qr_png"`
	ExpiresIn int    `json:"expires_in"`
}

// startScan 向站点申请一次扫码授权登录，返回授权码、确认页地址与二维码 PNG（base64）。
func startScan(ctx context.Context, server, device string) (*scanStartResult, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	form := url.Values{"device": {device}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/v1/client/scan/start", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return nil, errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var msg struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Error != "" {
			return nil, errors.New(msg.Error)
		}
		return nil, fmt.Errorf("站点返回 HTTP %d", resp.StatusCode)
	}
	var out scanStartResult
	if err := json.Unmarshal(body, &out); err != nil || out.Code == "" || out.QRPng == "" {
		return nil, errors.New("站点返回的扫码授权结果无效")
	}
	return &out, nil
}

// pollScan 轮询扫码授权状态。status == "approved" 时返回一次性下发的站点密钥。
func pollScan(ctx context.Context, server, code string) (string, *keyFile, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/api/v1/client/scan/"+url.PathEscape(code), nil)
	if err != nil {
		return "", nil, err
	}
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return "", nil, errors.New("网络不可用或站点无法访问")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return "invalid", nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("站点返回 HTTP %d", resp.StatusCode)
	}
	var out struct {
		Status string          `json:"status"`
		Key    json.RawMessage `json:"key"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", nil, errors.New("站点返回的授权状态无效")
	}
	if out.Status == "approved" {
		if len(out.Key) == 0 {
			return "", nil, errors.New("站点未返回客户端密钥")
		}
		k, err := parseKeyFile(out.Key)
		if err != nil {
			return "", nil, err
		}
		return "approved", k, nil
	}
	return out.Status, nil, nil
}

type serverVersionInfo struct {
	LatestVersion  string `json:"latest_version"`
	MinVersion     string `json:"min_version"`
	DownloadURL    string `json:"download_url"`
	StaticVersion  string `json:"static_version"`
	StaticDigest   string `json:"static_digest"`
	StaticManifest string `json:"static_manifest"`
}

type clientVersionStatus struct {
	Current         string `json:"current"`
	Latest          string `json:"latest"`
	Min             string `json:"min"`
	UpdateAvailable bool   `json:"update_available"`
	Unsupported     bool   `json:"unsupported"`
	DownloadURL     string `json:"download_url"`
}

func fetchServerVersion(ctx context.Context, server string) (*serverVersionInfo, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/api/v1/client/version", nil)
	if err != nil {
		return nil, err
	}
	setClientHeaders(req)
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("站点返回 HTTP %d", resp.StatusCode)
	}
	var out serverVersionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// parseVersionSegments 把 "v1.2.3" 解析为整数片段（非数字尾部忽略）。
func parseVersionSegments(v string) []int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n := 0
		for _, r := range p {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
		}
		out = append(out, n)
	}
	return out
}

// compareVersions 比较两个版本号：a<b 返回 -1，相等返回 0，a>b 返回 1。
func compareVersions(a, b string) int {
	as := parseVersionSegments(a)
	bs := parseVersionSegments(b)
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		var av, bv int
		if i < len(as) {
			av = as[i]
		}
		if i < len(bs) {
			bv = bs[i]
		}
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return 0
}

func buildVersionStatus(info *serverVersionInfo) *clientVersionStatus {
	st := &clientVersionStatus{
		Current:     clientVersion,
		Latest:      info.LatestVersion,
		Min:         info.MinVersion,
		DownloadURL: info.DownloadURL,
	}
	if info.LatestVersion != "" && compareVersions(clientVersion, info.LatestVersion) < 0 {
		st.UpdateAvailable = true
	}
	if info.MinVersion != "" && compareVersions(clientVersion, info.MinVersion) < 0 {
		st.Unsupported = true
	}
	return st
}

// isVersionNewer 判断 available 是否比 current 新（供单测与调用方使用）。
func isVersionNewer(available, current string) bool {
	return compareVersions(current, available) < 0
}
