package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVoteExportCSV(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/client/votes/42/export" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tbk" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte("option,count\nA,3\n"))
	}))
	defer srv.Close()
	api := &clientAPI{server: srv.URL, token: "tbk", hc: srv.Client()}
	got, err := api.VoteExportCSV(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "option,count\nA,3\n" {
		t.Fatalf("csv=%q", got)
	}
}

func TestTOTPRegenerateRecoveryCodes(t *testing.T) {
	var gotPath string
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"recovery_codes":["AAAA-1111","BBBB-2222"]}`))
	}))
	defer srv.Close()
	api := &clientAPI{server: srv.URL, token: "tbk", hc: srv.Client()}
	codes, err := api.TOTPRegenerateRecoveryCodes(context.Background(), "123456")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/client/settings/totp/recovery-codes/regenerate" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotBody["code"] != "123456" {
		t.Fatalf("request body=%v", gotBody)
	}
	if len(codes) != 2 || codes[0] != "AAAA-1111" {
		t.Fatalf("codes=%v", codes)
	}
}
