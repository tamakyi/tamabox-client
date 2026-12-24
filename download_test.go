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
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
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
	direct := httptest.NewServer(http.HandlerFunc(slowHandler))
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
	if _, err := svc.Start(&updateSpec{Version: "1.0.3", DownloadURL: direct.URL + "/app.exe"}); err != nil {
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	if _, err := svc.Start(&updateSpec{Version: "1.0.3", DownloadURL: srv.URL + "/missing.exe"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := waitUpdateState(t, svc, updateStateError)
	if !strings.Contains(snap.Error, "404") {
		t.Fatalf("error = %q", snap.Error)
	}
}
