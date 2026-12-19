package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUpdateRoutesLifecycle(t *testing.T) {
	payload := []byte("new-client-binary")
	sum := testSHA256(payload)
	assetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = fmt.Fprintf(w, "%s  app.exe\n", sum)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer assetSrv.Close()

	applied := make(chan string, 1)
	svc := newUpdateService()
	svc.mirrors = nil
	svc.updatesDir = func() (string, error) { return t.TempDir(), nil }
	svc.apply = func(path string, spec updateSpec) error {
		applied <- path
		return nil
	}
	old := desktopUpdates
	desktopUpdates = svc
	t.Cleanup(func() { desktopUpdates = old })

	manager := newProfileManager(filepath.Join(t.TempDir(), "client.key"))
	base, stop, err := startLocalServerWithManager(manager)
	if err != nil {
		t.Fatalf("start local server: %v", err)
	}
	defer stop()

	resp, err := http.Get(base + "update")
	if err != nil {
		t.Fatalf("GET /update: %v", err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(page, []byte("/api/update/start")) {
		t.Fatalf("GET /update status=%d", resp.StatusCode)
	}

	body := fmt.Sprintf(`{"version":"1.0.3","download_url":%q,"checksum_url":%q}`, assetSrv.URL+"/app.exe", assetSrv.URL+"/app.exe.sha256")
	resp, err = http.Post(base+"api/update/start", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST start: %v", err)
	}
	var started struct {
		OK     bool           `json:"ok"`
		Update updateSnapshot `json:"update"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&started)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !started.OK || started.Update.State == "" {
		t.Fatalf("start status=%d resp=%+v", resp.StatusCode, started)
	}
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatalf("apply not called, state=%+v", svc.Snapshot())
	}

	resp, err = http.Get(base + "api/update/state")
	if err != nil {
		t.Fatalf("GET state: %v", err)
	}
	var state updateSnapshot
	_ = json.NewDecoder(resp.Body).Decode(&state)
	_ = resp.Body.Close()
	if state.State != updateStateRestarting || !state.ChecksumVerified {
		t.Fatalf("state = %+v", state)
	}
}
