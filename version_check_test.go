package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newGitHubReleaseStub(t *testing.T, tag string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"tag_name": tag,
			"assets": []map[string]string{
				{"name": githubClientAssetName, "browser_download_url": "https://gh.example/tamabox-client-latest.exe"},
				{"name": githubClientChecksumAssetName, "browser_download_url": "https://gh.example/tamabox-client-latest.exe.sha256"},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchVersionGitHubWithoutSite(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	gh := newGitHubReleaseStub(t, "v1.5.0")
	oldURL := githubLatestReleaseURL
	githubLatestReleaseURL = gh.URL
	t.Cleanup(func() { githubLatestReleaseURL = oldURL })

	st, err := fetchVersionStatus(context.Background(), "")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !st.UpdateAvailable || st.Latest != "1.5.0" || st.Unsupported {
		t.Fatalf("status = %+v", st)
	}
	if st.DownloadURL != "https://gh.example/tamabox-client-latest.exe" ||
		st.ChecksumURL != "https://gh.example/tamabox-client-latest.exe.sha256" {
		t.Fatalf("urls = %q %q", st.DownloadURL, st.ChecksumURL)
	}
}

func TestFetchVersionMergesServerMinVersion(t *testing.T) {
	old := clientVersion
	clientVersion = "1.0.0"
	t.Cleanup(func() { clientVersion = old })

	gh := newGitHubReleaseStub(t, "v1.3.0")
	oldURL := githubLatestReleaseURL
	githubLatestReleaseURL = gh.URL
	t.Cleanup(func() { githubLatestReleaseURL = oldURL })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"latest_version": "1.2.0",
			"min_version":    "1.1.0",
			"download_url":   "https://box.example.com/old.exe",
		})
	}))
	defer srv.Close()

	st, err := fetchVersionStatus(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if st.Latest != "1.3.0" || st.Min != "1.1.0" || !st.UpdateAvailable || !st.Unsupported {
		t.Fatalf("status = %+v", st)
	}
	if st.DownloadURL != "https://gh.example/tamabox-client-latest.exe" {
		t.Fatalf("download url = %q", st.DownloadURL)
	}
}
