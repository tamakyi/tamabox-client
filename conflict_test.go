package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestConflictHeadersAndExplicitOverwrite(t *testing.T) {
	var mu sync.Mutex
	current := "rev1"
	var lastRev, lastForce string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/client/questions/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rev := current
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": 7, "content": "q", "answer": "old", "answer_revision": rev,
		})
	})
	mux.HandleFunc("/api/v1/client/questions/7/answer", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastRev = r.Header.Get("X-Edit-Revision")
		lastForce = r.Header.Get("X-Edit-Force")
		if lastForce != "1" && lastRev != current {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": "updated elsewhere", "conflict": true, "code": "edit_conflict", "revision": current,
			})
			return
		}
		switch current {
		case "rev1":
			current = "rev2"
		case "rev5":
			current = "rev6"
		case "rev2":
			current = "rev5"
		case "rev3":
			current = "rev4"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true, "message": "saved",
			"question": map[string]interface{}{"id": 7, "content": "q", "answer": "mine", "answer_revision": current},
		})
	})
	mux.HandleFunc("/api/v1/client/settings", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rev := current
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"revision": "s-" + rev, "user": map[string]interface{}{"id": 1}})
	})
	mux.HandleFunc("/api/v1/client/settings/tags", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastRev = r.Header.Get("X-Edit-Revision")
		lastForce = r.Header.Get("X-Edit-Force")
		if lastForce != "1" && lastRev != "s-"+current {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": "updated elsewhere", "conflict": true, "code": "edit_conflict", "revision": "s-" + current,
			})
			return
		}
		switch current {
		case "rev6":
			current = "rev7"
		case "rev2":
			current = "rev5"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "revision": "s-" + current})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	api := newClientAPI(&keyFile{Version: 1, Server: srv.URL, Token: "tbk_test"})
	ctx := context.Background()

	if _, err := api.GetQuestion(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if _, d, err := api.AnswerQuestion(ctx, 7, "mine", ""); err != nil || d.AnswerRevision != "rev2" {
		t.Fatalf("first answer err=%v detail=%+v", err, d)
	}
	// Another device writes rev5 without this client seeing it: cache stays rev2 -> conflict.
	mu.Lock()
	current = "rev5"
	mu.Unlock()
	_, _, err := api.AnswerQuestion(ctx, 7, "mine", "")
	var ae *apiError
	if !errors.As(err, &ae) || !ae.Conflict || ae.Status != http.StatusConflict || ae.Revision != "rev5" {
		t.Fatalf("want typed 409 conflict rev5, got %#v", err)
	}
	if lastRev != "rev2" || lastForce != "" {
		t.Fatalf("stale request headers = %q force=%q", lastRev, lastForce)
	}
	// Explicit force retries with the original loaded revision and succeeds; response advances cache.
	if _, d, err := api.AnswerQuestion(ctx, 7, "mine", "", true); err != nil || d.AnswerRevision != "rev6" {
		t.Fatalf("forced answer err=%v detail=%+v", err, d)
	}
	if lastRev != "rev2" || lastForce != "1" {
		t.Fatalf("forced request headers = %q force=%q", lastRev, lastForce)
	}

	// Settings: GET caches s-rev6, a successful write returns s-rev7 and updates cache without GET.
	settings, err := api.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.UpdateTags(ctx, "tag1", true); err != nil {
		t.Fatalf("first tags update: %v (rev=%q cached=%q)", err, lastRev, settings.Revision)
	}
	mu.Lock()
	current = "rev2" // simulate another device changing settings to s-rev2
	mu.Unlock()
	// current is now rev2; cache is s-rev7 -> conflict.
	err = api.UpdateTags(ctx, "tag2", true)
	if !errors.As(err, &ae) || !ae.Conflict || ae.Revision != "s-rev2" {
		t.Fatalf("want settings conflict rev s-rev2, got %#v", err)
	}
	if err := api.UpdateTags(ctx, "tag2", true, true); err != nil {
		t.Fatalf("forced tags update: %v", err)
	}
	if lastRev != "s-rev7" || lastForce != "1" {
		t.Fatalf("forced settings headers = %q force=%q", lastRev, lastForce)
	}
}
