package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/gen2brain/webp"
)

func gradientImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// 伪随机噪声模拟照片：纯渐变 PNG 压得太小，WebP 反而可能更大。
	seed := uint32(12345)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed ^= seed << 13
			seed ^= seed >> 17
			seed ^= seed << 5
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(seed),
				G: uint8(seed >> 8),
				B: uint8(seed >> 16),
				A: 255,
			})
		}
	}
	return img
}

func writePNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, gradientImage(w, h)); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return path
}

func TestPrepareUploadImageConvertsToWebP(t *testing.T) {
	dir := t.TempDir()
	src := writePNG(t, dir, "photo.png", 320, 200)

	uploadPath, uploadName, cleanup := prepareUploadImage(src)
	defer cleanup()

	if uploadName != "photo.webp" {
		t.Fatalf("uploadName = %q, want photo.webp", uploadName)
	}
	if uploadPath == src {
		t.Fatalf("expected converted temp file, got original path")
	}
	data, err := os.ReadFile(uploadPath)
	if err != nil {
		t.Fatalf("read converted: %v", err)
	}
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		t.Fatalf("converted bytes are not WebP")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "webp" || cfg.Width != 320 || cfg.Height != 200 {
		t.Fatalf("decoded config = %+v format=%q err=%v", cfg, format, err)
	}
	cleanup()
	if _, err := os.Stat(uploadPath); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove temp file: %v", err)
	}
}

func TestPrepareUploadImageResizesToMaxSide(t *testing.T) {
	dir := t.TempDir()
	src := writePNG(t, dir, "wide.png", 1700, 850)

	uploadPath, _, cleanup := prepareUploadImage(src)
	defer cleanup()
	if uploadPath == src {
		t.Fatalf("expected oversized PNG to be converted")
	}
	data, err := os.ReadFile(uploadPath)
	if err != nil {
		t.Fatalf("read converted: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "webp" {
		t.Fatalf("decode config: format=%q err=%v", format, err)
	}
	if cfg.Width != uploadWebPMaxSide || cfg.Height != uploadWebPMaxSide/2 {
		t.Fatalf("size = %dx%d, want %dx%d", cfg.Width, cfg.Height, uploadWebPMaxSide, uploadWebPMaxSide/2)
	}
}

func TestPrepareUploadImageSkipsGIFAndWebP(t *testing.T) {
	dir := t.TempDir()

	gifPath := filepath.Join(dir, "anim.gif")
	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, gradientImage(16, 16), nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	if err := os.WriteFile(gifPath, gifBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write gif: %v", err)
	}
	gotPath, gotName, cleanup := prepareUploadImage(gifPath)
	cleanup()
	if gotPath != gifPath || gotName != "anim.gif" {
		t.Fatalf("GIF should pass through: path=%q name=%q", gotPath, gotName)
	}

	webpPath := filepath.Join(dir, "already.webp")
	var webpBuf bytes.Buffer
	if err := webp.Encode(&webpBuf, gradientImage(64, 64), webp.Options{Quality: 80}); err != nil {
		t.Fatalf("encode webp: %v", err)
	}
	if err := os.WriteFile(webpPath, webpBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write webp: %v", err)
	}
	gotPath, gotName, cleanup = prepareUploadImage(webpPath)
	cleanup()
	if gotPath != webpPath || gotName != "already.webp" {
		t.Fatalf("compliant WebP should pass through: path=%q name=%q", gotPath, gotName)
	}
}

func TestPrepareUploadImageAppliesJPEGOrientation(t *testing.T) {
	dir := t.TempDir()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, gradientImage(200, 100), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	body := raw.Bytes()

	// 构造 TIFF Orientation=6（顺时针 90，宽高应互换）。
	tiff := []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0}
	entry := make([]byte, 12)
	binary.LittleEndian.PutUint16(entry[0:2], 0x0112)
	binary.LittleEndian.PutUint16(entry[2:4], 3)
	binary.LittleEndian.PutUint32(entry[4:8], 1)
	binary.LittleEndian.PutUint16(entry[8:10], 6)
	tiff = append(tiff, entry...)
	tiff = append(tiff, 0, 0, 0, 0)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:4], uint16(len(payload)+2))
	seg = append(seg, payload...)
	withExif := append(append(append([]byte{}, body[:2]...), seg...), body[2:]...)

	path := filepath.Join(dir, "portrait.jpg")
	if err := os.WriteFile(path, withExif, 0o600); err != nil {
		t.Fatalf("write jpeg: %v", err)
	}
	uploadPath, uploadName, cleanup := prepareUploadImage(path)
	defer cleanup()
	if uploadName != "portrait.webp" {
		t.Fatalf("uploadName = %q, want portrait.webp", uploadName)
	}
	data, err := os.ReadFile(uploadPath)
	if err != nil {
		t.Fatalf("read converted: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "webp" {
		t.Fatalf("decode config: format=%q err=%v", format, err)
	}
	if cfg.Width != 100 || cfg.Height != 200 {
		t.Fatalf("oriented size = %dx%d, want 100x200", cfg.Width, cfg.Height)
	}
}
