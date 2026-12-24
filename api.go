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
	"sync"
	"time"
)

var clientTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 32
	t.MaxIdleConnsPerHost = 8
	t.IdleConnTimeout = 90 * time.Second
	return t
}()

var sharedClientHTTP = &http.Client{Timeout: 10 * time.Second, Transport: clientTransport}

func clientHTTP() *http.Client {
	return sharedClientHTTP
}

func setClientHeaders(req *http.Request) {
	req.Header.Set("User-Agent", "TamaBoxClient/"+currentClientVersion())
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
	ChecksumURL    string `json:"checksum_url,omitempty"`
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
	ChecksumURL     string `json:"checksum_url,omitempty"`
}

const (
	githubClientRepo              = "tamakyi/tamabox-client"
	githubClientAssetName         = "tamabox-client-latest.exe"
	githubClientChecksumAssetName = "tamabox-client-latest.exe.sha256"
)

// githubLatestReleaseURL 可被单测替换，避免测试访问真实 GitHub。
var githubLatestReleaseURL = "https://api.github.com/repos/" + githubClientRepo + "/releases/latest"

// githubClientReleaseURL 是手动下载更新的仓库发布页。
var githubClientReleaseURL = "https://github.com/" + githubClientRepo + "/releases/latest"

func githubAssetURL(tag, asset string) string {
	if tag == "" {
		return "https://github.com/" + githubClientRepo + "/releases/latest/download/" + asset
	}
	return "https://github.com/" + githubClientRepo + "/releases/download/" + url.PathEscape(tag) + "/" + asset
}

// fetchGitHubLatestVersion 直接读取 GitHub 最新 Release，作为客户端版本检查的首选来源。
// 只接受有效版本标签与 HTTPS 资产地址；下载/校验资产缺失时回退到固定命名资产地址。
func fetchGitHubLatestVersion(ctx context.Context) (*serverVersionInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubLatestReleaseURL, nil)
	if err != nil {
		return nil, err
	}
	setClientHeaders(req)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := clientHTTP().Do(req)
	if err != nil {
		return nil, errors.New("GitHub 不可达")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub 返回 HTTP %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&rel); err != nil {
		return nil, errors.New("GitHub Release 数据无效")
	}
	tag := strings.TrimSpace(rel.TagName)
	version := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	if tag == "" || version == "" || version[0] < '0' || version[0] > '9' {
		return nil, errors.New("GitHub Release 版本号无效")
	}
	out := &serverVersionInfo{
		LatestVersion: version,
		DownloadURL:   githubAssetURL(tag, githubClientAssetName),
		ChecksumURL:   githubAssetURL(tag, githubClientChecksumAssetName),
	}
	for _, a := range rel.Assets {
		u := safeDownloadURL(a.BrowserDownloadURL)
		if u == "" {
			continue
		}
		switch a.Name {
		case githubClientAssetName:
			out.DownloadURL = u
		case githubClientChecksumAssetName:
			out.ChecksumURL = u
		}
	}
	return out, nil
}

// fetchVersionStatus 检查更新：GitHub Release 优先，站点接口作为兜底并补充最低版本策略。
// 两者都不可用时返回错误；只要任一可用就合并可用信息。
func fetchVersionStatus(ctx context.Context, server string) (*clientVersionStatus, error) {
	var gh, srv *serverVersionInfo
	var ghErr, srvErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		gh, ghErr = fetchGitHubLatestVersion(ctx)
	}()
	if server != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, srvErr = fetchServerVersion(ctx, server)
		}()
	}
	wg.Wait()
	if gh == nil && srv == nil {
		if server == "" {
			return nil, errors.New("GitHub 不可达")
		}
		if ghErr != nil && srvErr != nil {
			return nil, fmt.Errorf("GitHub 与站点均无法访问")
		}
		if ghErr != nil {
			return nil, ghErr
		}
		return nil, srvErr
	}
	merged := &serverVersionInfo{}
	if gh != nil {
		*merged = *gh
	}
	if srv != nil {
		if merged.LatestVersion == "" || (srv.LatestVersion != "" && compareVersions(srv.LatestVersion, merged.LatestVersion) > 0) {
			merged.LatestVersion = srv.LatestVersion
		}
		merged.MinVersion = srv.MinVersion
		if merged.DownloadURL == "" {
			merged.DownloadURL = srv.DownloadURL
		}
		if merged.ChecksumURL == "" {
			merged.ChecksumURL = srv.ChecksumURL
		}
	}
	return buildVersionStatus(merged), nil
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
		Current:     currentClientVersion(),
		Latest:      info.LatestVersion,
		Min:         info.MinVersion,
		DownloadURL: info.DownloadURL,
		ChecksumURL: info.ChecksumURL,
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
