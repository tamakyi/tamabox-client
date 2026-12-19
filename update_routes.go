package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func writeUpdateResponse(w http.ResponseWriter, status int, snap updateSnapshot, err error) {
	if err != nil {
		writeJSON(w, status, struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}{false, err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		OK     bool           `json:"ok"`
		Update updateSnapshot `json:"update"`
	}{true, snap})
}

func registerUpdateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		page, err := renderUpdateHTML()
		if err != nil {
			http.Error(w, "render error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})

	mux.HandleFunc("/api/update/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSON(w, http.StatusOK, desktopUpdates.Snapshot())
	})

	mux.HandleFunc("/api/update/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		var req struct {
			Version     string `json:"version"`
			DownloadURL string `json:"download_url"`
			ChecksumURL string `json:"checksum_url"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req)
		var spec *updateSpec
		if strings.TrimSpace(req.DownloadURL) != "" {
			u := safeDownloadURL(req.DownloadURL)
			if u == "" {
				writeImportError(w, http.StatusBadRequest, "下载地址无效")
				return
			}
			spec = &updateSpec{Version: req.Version, DownloadURL: u, ChecksumURL: safeDownloadURL(req.ChecksumURL)}
		}
		snap, err := desktopUpdates.Start(spec)
		if err != nil {
			writeImportError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUpdateResponse(w, http.StatusOK, snap, nil)
	})

	mux.HandleFunc("/api/update/retry", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeImportError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !sameLocalOrigin(r) {
			writeImportError(w, http.StatusForbidden, "来源不被允许")
			return
		}
		snap, err := desktopUpdates.Retry()
		if err != nil {
			writeImportError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUpdateResponse(w, http.StatusOK, snap, nil)
	})
}
