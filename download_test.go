package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func waitUpdateState(t *testing.T, svc *updateService, states ...string) updateSnapshot {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		snap := svc.Snapshot()
		for _, state := range states {
			if snap.State == state {
				return snap
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %v, current=%+v", states, snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSanitizeVersionName(t *testing.T) {
	if got := sanitizeVersionName(" v1.0.3 "); got != "v1.0.3" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeVersionName("../../evil"); got != "evil" {
		t.Fatalf("traversal = %q", got)
	}
	if got := sanitizeVersionName(""); got != "latest" {
		t.Fatalf("empty = %q", got)
	}
}

func TestParseApplyUpdateArgsAndFilter(t *testing.T) {
	args, err := encodeApplyUpdateArgs(&applyUpdatePlan{
		Target:     `C:\Apps\tamabox.exe`,
		WaitPID:    1234,
		LaunchArgs: []string{"-key", `C:\Users\a\client.key`},
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	plan, handled, err := parseApplyUpdateArgs(args)
	if !handled || err != nil {
		t.Fatalf("parse handled=%v err=%v", handled, err)
	}
	if plan.Target != `C:\Apps\tamabox.exe` || plan.WaitPID != 1234 || len(plan.LaunchArgs) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if got := filterApplyUpdateArgs([]string{"-key", "x", applyUpdateArg, "y"}); len(got) != 2 || got[0] != "-key" {
		t.Fatalf("filter = %v", got)
	}
}

func TestUpdateServiceDownloadVerifyApply(t *testing.T) {
	payload := []byte(strings.Repeat("A", 32*1024))
	sum := testSHA256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  tamabox.exe\n", sum)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{
		Version:     "1.0.3",
		DownloadURL: srv.URL + "/app.exe",
		ChecksumURL: srv.URL + "/app.exe.sha256",
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	var path string
	select {
	case path = <-applied:
	case <-time.After(5 * time.Second):
		t.Fatalf("apply not called, state=%+v", svc.Snapshot())
	}
	if filepath.Base(path) != "tamabox-client-1.0.3.exe" {
		t.Fatalf("path = %q", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("content mismatch: err=%v len=%d", err, len(got))
	}
	snap := svc.Snapshot()
	if snap.State != updateStateRestarting || snap.Percent != 100 || !snap.ChecksumVerified || snap.MirrorUsed {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestUpdateServiceSlowFallsBackToMirror(t *testing.T) {
	payload := bytes.Repeat([]byte("B"), 64*1024)
	sum := testSHA256(payload)
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", sum)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		flusher, _ := w.(http.Flusher)
		for off := 0; off < len(payload); off += 1024 {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			_, _ = w.Write(payload[off : off+1024])
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer direct.Close()
	var mirrorChecksumHits int32
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			atomic.AddInt32(&mirrorChecksumHits, 1)
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", sum)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer mirror.Close()

	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = []string{mirror.URL + "/"}
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	svc.slowWindow = 80 * time.Millisecond
	svc.minSpeed = 40 * 1024
	svc.slowMinSize = 0
	svc.stallTimeout = 0
	if _, err := svc.Start(&updateSpec{
		Version:     "1.0.3",
		DownloadURL: direct.URL + "/app.exe",
		ChecksumURL: direct.URL + "/app.exe.sha256",
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatalf("apply not called, state=%+v", svc.Snapshot())
	}
	snap := svc.Snapshot()
	if !snap.MirrorUsed || !snap.ChecksumVerified {
		t.Fatalf("snapshot = %+v", snap)
	}
	if got := atomic.LoadInt32(&mirrorChecksumHits); got != 0 {
		t.Fatalf("加速镜像不应被请求校验文件，实际请求 %d 次", got)
	}
}

func TestUpdateServiceChecksumMismatch(t *testing.T) {
	payload := []byte("real-payload")
	wrong := testSHA256([]byte("other-payload"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", wrong)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	called := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	svc.apply = func(path string, spec updateSpec) error {
		called <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{
		Version:     "1.0.3",
		DownloadURL: srv.URL + "/app.exe",
		ChecksumURL: srv.URL + "/app.exe.sha256",
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitUpdateState(t, svc, updateStateError)
	if !strings.Contains(snap.Error, "SHA-256") {
		t.Fatalf("error = %q", snap.Error)
	}
	select {
	case <-called:
		t.Fatal("checksum mismatch must not apply")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestUpdateServiceBothSlowExposesReleaseURL(t *testing.T) {
	payload := bytes.Repeat([]byte("C"), 64*1024)
	sum := testSHA256(payload)
	slowHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		flusher, _ := w.(http.Flusher)
		for off := 0; off < len(payload); off += 1024 {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			_, _ = w.Write(payload[off : off+1024])
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", sum)
			return
		}
		slowHandler(w, r)
	}))
	defer direct.Close()
	mirror := httptest.NewServer(http.HandlerFunc(slowHandler))
	defer mirror.Close()

	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = []string{mirror.URL + "/"}
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	svc.slowWindow = 80 * time.Millisecond
	svc.minSpeed = 40 * 1024
	svc.slowMinSize = 0
	svc.stallTimeout = 0
	if _, err := svc.Start(&updateSpec{Version: "1.0.3", DownloadURL: direct.URL + "/app.exe", ChecksumURL: direct.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitUpdateState(t, svc, updateStateError)
	if snap.ReleaseURL == "" || !strings.Contains(snap.ReleaseURL, "github.com/tamakyi/tamabox-client/releases") {
		t.Fatalf("release url = %q", snap.ReleaseURL)
	}
	if !strings.Contains(snap.Error, "较慢") {
		t.Fatalf("error = %q", snap.Error)
	}
	select {
	case <-applied:
		t.Fatal("both slow must not apply")
	default:
	}
}

func TestUpdateServiceHTTPError(t *testing.T) {
	payload := []byte("payload")
	sum := testSHA256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", sum)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	if _, err := svc.Start(&updateSpec{Version: "1.0.3", DownloadURL: srv.URL + "/missing.exe", ChecksumURL: srv.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitUpdateState(t, svc, updateStateError)
	if !strings.Contains(snap.Error, "404") {
		t.Fatalf("error = %q", snap.Error)
	}
}

// assertNoUpdateApplied 等待状态机进入 error 并确认 apply 从未被调用、目录里没有残留安装包。
func assertUpdateFailsClosed(t *testing.T, svc *updateService, dir string, applied <-chan string) updateSnapshot {
	t.Helper()
	snap := waitUpdateState(t, svc, updateStateError)
	// 给可能被错误调度的 apply 一点时间暴露。
	time.Sleep(80 * time.Millisecond)
	select {
	case path := <-applied:
		t.Fatalf("校验失败时绝不能调用 apply，实际传入 %q", path)
	default:
	}
	if snap.State != updateStateError || snap.ChecksumVerified {
		t.Fatalf("snapshot = %+v", snap)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".exe") || strings.HasSuffix(e.Name(), ".exe.part") {
			t.Fatalf("失败后不应残留安装包：%s", e.Name())
		}
	}
	return snap
}

func TestUpdateServiceMissingChecksumFailsClosed(t *testing.T) {
	var downloads int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&downloads, 1)
		_, _ = w.Write([]byte("arbitrary-exe-bytes"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{Version: "99.0.0", DownloadURL: srv.URL + "/app.exe"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := assertUpdateFailsClosed(t, svc, dir, applied)
	if !strings.Contains(snap.Error, "校验文件") || !strings.Contains(snap.Error, "ChecksumURL") {
		t.Fatalf("应保留可读的缺少校验文件错误，got %q", snap.Error)
	}
	if got := atomic.LoadInt32(&downloads); got != 0 {
		t.Fatalf("没有校验文件时不应下载安装包，实际请求 %d 次", got)
	}
}

func TestUpdateServiceChecksum404FailsClosed(t *testing.T) {
	payload := []byte("arbitrary-exe-bytes")
	var downloads int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&downloads, 1)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{Version: "99.0.0", DownloadURL: srv.URL + "/app.exe", ChecksumURL: srv.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := assertUpdateFailsClosed(t, svc, dir, applied)
	if !strings.Contains(snap.Error, "404") || !strings.Contains(snap.Error, "校验文件") {
		t.Fatalf("error = %q", snap.Error)
	}
	if got := atomic.LoadInt32(&downloads); got != 0 {
		t.Fatalf("校验文件 404 时不应下载安装包，实际请求 %d 次", got)
	}
}

func TestUpdateServiceChecksumInvalidFormatFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte("this-is-not-a-sha256"))
			return
		}
		_, _ = w.Write([]byte("arbitrary-exe-bytes"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{Version: "99.0.0", DownloadURL: srv.URL + "/app.exe", ChecksumURL: srv.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := assertUpdateFailsClosed(t, svc, dir, applied)
	if !strings.Contains(snap.Error, "格式无效") {
		t.Fatalf("error = %q", snap.Error)
	}
}

func TestUpdateServiceMirrorHashIsNotTrustRoot(t *testing.T) {
	legit := []byte("legit-payload")
	legitSum := testSHA256(legit)
	tampered := []byte("mirror-tampered-payload")
	tamperedSum := testSHA256(tampered)
	var mirrorChecksumHits int32
	var mirrorPackageHits int32

	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", legitSum)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer direct.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			atomic.AddInt32(&mirrorChecksumHits, 1)
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", tamperedSum)
			return
		}
		atomic.AddInt32(&mirrorPackageHits, 1)
		w.Header().Set("Content-Length", strconv.Itoa(len(tampered)))
		_, _ = w.Write(tampered)
	}))
	defer mirror.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = []string{mirror.URL + "/"}
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{Version: "99.0.0", DownloadURL: direct.URL + "/app.exe", ChecksumURL: direct.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := assertUpdateFailsClosed(t, svc, dir, applied)
	if !strings.Contains(snap.Error, "SHA-256") {
		t.Fatalf("镜像假包与直连期望哈希不一致时必须报校验失败，got %q", snap.Error)
	}
	if got := atomic.LoadInt32(&mirrorChecksumHits); got != 0 {
		t.Fatalf("镜像提供的哈希绝不能作为信任根，实际请求镜像校验文件 %d 次", got)
	}
	if got := atomic.LoadInt32(&mirrorPackageHits); got != 1 {
		t.Fatalf("镜像只应下载安装包一次，实际 %d 次", got)
	}
}

func TestUpdateServiceMirrorCannotSupplyMissingChecksum(t *testing.T) {
	tampered := []byte("mirror-tampered-payload")
	tamperedSum := testSHA256(tampered)
	var mirrorChecksumHits int32

	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer direct.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			atomic.AddInt32(&mirrorChecksumHits, 1)
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", tamperedSum)
			return
		}
		_, _ = w.Write(tampered)
	}))
	defer mirror.Close()

	dir := t.TempDir()
	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = []string{mirror.URL + "/"}
	svc.updatesDir = func() (string, error) { return dir, nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	if _, err := svc.Start(&updateSpec{Version: "99.0.0", DownloadURL: direct.URL + "/app.exe", ChecksumURL: direct.URL + "/app.exe.sha256"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := assertUpdateFailsClosed(t, svc, dir, applied)
	if !strings.Contains(snap.Error, "404") {
		t.Fatalf("error = %q", snap.Error)
	}
	if got := atomic.LoadInt32(&mirrorChecksumHits); got != 0 {
		t.Fatalf("直连校验文件 404 时不得向镜像取哈希，实际请求 %d 次", got)
	}
}

func TestTrustedChecksumURL(t *testing.T) {
	ok := []struct{ checksum, download string }{
		{"https://github.com/o/r/releases/download/v1/app.exe.sha256", "https://github.com/o/r/releases/download/v1/app.exe"},
		{"https://box.example.com/dl/app.exe.sha256", "https://box.example.com/dl/app.exe"},
		{"https://objects.githubusercontent.com/x.sha256", "https://cdn.example.com/app.exe"},
		{"http://127.0.0.1:8080/app.exe.sha256", "http://127.0.0.1:8080/app.exe"},
	}
	for _, tc := range ok {
		if _, err := trustedChecksumURL(tc.checksum, tc.download); err != nil {
			t.Errorf("trustedChecksumURL(%q, %q) = %v, want ok", tc.checksum, tc.download, err)
		}
	}
	bad := []struct{ checksum, download string }{
		{"", "https://github.com/o/r/releases/download/v1/app.exe"},
		{"http://evil.example.com/app.exe.sha256", "https://github.com/o/r/releases/download/v1/app.exe"},
		{"https://gh-proxy.com/https://github.com/o/r/releases/download/v1/app.exe.sha256", "https://github.com/o/r/releases/download/v1/app.exe"},
		{"https://evil.example.com/app.exe.sha256", "https://box.example.com/app.exe"},
		{"https://gh-proxy.com/https://github.com/o/r/releases/download/v1/app.exe.sha256", "https://github.com/o/r/releases/download/v1/app.exe"},
		{"file:///C:/app.exe.sha256", "https://github.com/o/r/releases/download/v1/app.exe"},
	}
	for _, tc := range bad {
		if _, err := trustedChecksumURL(tc.checksum, tc.download); err == nil {
			t.Errorf("trustedChecksumURL(%q, %q) = ok, want error", tc.checksum, tc.download)
		}
	}
}

func TestUpdateCanAutoApplyRequiresTrustedChecksum(t *testing.T) {
	base := clientVersionStatus{Latest: "99.0.0", Current: "1.0.0", UpdateAvailable: true, DownloadURL: "https://github.com/o/r/releases/download/v99/app.exe"}
	if updateCanAutoApply(&base) {
		t.Fatal("缺少 ChecksumURL 的更新不应显示为可自动更新")
	}
	bad := base
	bad.ChecksumURL = "https://evil.example.com/app.exe.sha256"
	if updateCanAutoApply(&bad) {
		t.Fatal("不可信 ChecksumURL 的更新不应显示为可自动更新")
	}
	good := base
	good.ChecksumURL = "https://github.com/o/r/releases/download/v99/app.exe.sha256"
	if !updateCanAutoApply(&good) {
		t.Fatal("具备可信 ChecksumURL 的更新应允许自动更新")
	}
	svc := newUpdateService()
	if svc.prepareFromStatus(&base) {
		t.Fatal("prepareFromStatus 不应为无校验更新准备自动更新")
	}
}
