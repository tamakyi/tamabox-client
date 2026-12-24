package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 6))
	for y := 0; y < 6; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 14, G: 111, B: 208, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImageCacheReusesDiskAfterServerStops(t *testing.T) {
	data := testPNGBytes(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	}))
	url := srv.URL + "/picture.png"
	cache := newImageCacheAt(t.TempDir())
	got, err := cache.Load(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("first load returned wrong bytes")
	}
	got, err = cache.Load(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("second load should hit disk cache, requests=%d", hits.Load())
	}
	if !bytes.Equal(got, data) {
		t.Fatal("cached bytes differ")
	}
	srv.Close()
	got, err = cache.Load(context.Background(), url)
	if err != nil {
		t.Fatalf("cached image should load offline: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("offline cached bytes differ")
	}
	if _, _, err := image.Decode(bytes.NewReader(got)); err != nil {
		t.Fatalf("cached bytes are not an image: %v", err)
	}
}

func TestImageCacheRejectsInvalidAndEmpty(t *testing.T) {
	cache := newImageCacheAt(t.TempDir())
	if _, err := cache.Load(context.Background(), "javascript:alert(1)"); err == nil {
		t.Fatal("invalid URL should fail")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer srv.Close()
	if _, err := cache.Load(context.Background(), srv.URL+"/missing.png"); err == nil {
		t.Fatal("404 image should fail")
	}
}

func TestLoopbackImageFallbackOnlyForLocalHTTPS(t *testing.T) {
	for _, u := range []string{"https://127.0.0.1:5892/a.webp", "https://localhost:5892/a.webp", "https://[::1]:5892/a.webp"} {
		if !isLoopbackImageHTTPSURL(u) {
			t.Fatalf("loopback URL should allow fallback: %s", u)
		}
	}
	for _, u := range []string{"http://127.0.0.1:5892/a.webp", "https://example.com/a.webp", "https://127.0.0.1.evil.test/a.webp"} {
		if isLoopbackImageHTTPSURL(u) {
			t.Fatalf("non-local or non-HTTPS URL must not allow fallback: %s", u)
		}
	}
}

func TestImageCacheDeduplicatesConcurrentLoads(t *testing.T) {
	data := testPNGBytes(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	url := srv.URL + "/same.png"
	cache := newImageCacheAt(t.TempDir())

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := cache.Load(context.Background(), url)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, data) {
				errs <- os.ErrInvalid
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent load failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("concurrent loads should share one request, requests=%d", hits.Load())
	}
}

func TestImageCachePrunesOldFiles(t *testing.T) {
	cache := newImageCacheAt(t.TempDir())
	cache.maxFiles = 2
	data := testPNGBytes(t)
	for i := 0; i < 3; i++ {
		url := "https://example.test/" + string(rune('a'+i)) + ".png"
		if err := cache.store(cache.filePath(url), data); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(cache.dir)
	if err != nil {
		t.Fatal(err)
	}
	var images int
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".img" {
			images++
		}
	}
	if images > 2 {
		t.Fatalf("cache should prune to maxFiles, got %d img files", images)
	}
}
