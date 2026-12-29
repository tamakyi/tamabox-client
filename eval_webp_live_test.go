//go:build eval

package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gen2brain/webp"
)

// TestEvalClientWebPUpload 对真实部署的服务端验证客户端上传前转 WebP 的完整链路。
// 运行方式：EVAL_BASE=http://127.0.0.1:5877 go test -tags eval -run TestEvalClientWebPUpload -v .
func TestEvalClientWebPUpload(t *testing.T) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("EVAL_BASE")), "/")
	if base == "" {
		t.Skip("未设置 EVAL_BASE")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	web := newEvalWebSession(base)
	user, err := evalRegister(web, "wp")
	if err != nil {
		t.Fatalf("register owner: %v", err)
	}
	token, err := evalWebCreateKey(web, user.Password, "win-webp-live")
	if err != nil {
		t.Fatalf("create client key: %v", err)
	}
	api := newClientAPI(&keyFile{Version: 1, Server: base, Token: token})

	dir := t.TempDir()
	pngPath := filepath.Join(dir, "photo.png")
	jpgPath := filepath.Join(dir, "photo.jpg")
	misnamedPath := filepath.Join(dir, "already-webp.png")
	photo := noisyImage(640, 480)
	if err := writeImageFile(pngPath, func(w io.Writer) error { return png.Encode(w, photo) }); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := writeImageFile(jpgPath, func(w io.Writer) error { return jpeg.Encode(w, photo, &jpeg.Options{Quality: 90}) }); err != nil {
		t.Fatalf("write jpg: %v", err)
	}
	if err := writeImageFile(misnamedPath, func(w io.Writer) error {
		return webp.Encode(w, photo, webp.Options{Quality: 80})
	}); err != nil {
		t.Fatalf("write misnamed webp: %v", err)
	}

	type uploadCase struct {
		name     string
		path     string
		wantName string // 客户端实际发出的表单文件名后缀
	}
	cases := []uploadCase{
		{"png", pngPath, ".webp"},
		{"jpeg", jpgPath, ".webp"},
		{"webp-named-png", misnamedPath, ".png"},
	}

	for _, tc := range cases {
		t.Run("answer_"+tc.name, func(t *testing.T) {
			anon := newEvalWebSession(base)
			q, _, err := evalAsk(anon, user.Domain, "WebP 上传测试 "+tc.name, false, false)
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			uploadPath, uploadName, cleanup := prepareUploadImage(tc.path)
			expected, err := os.ReadFile(uploadPath)
			cleanup()
			if err != nil {
				t.Fatalf("read prepared upload: %v", err)
			}
			if !strings.HasSuffix(uploadName, tc.wantName) {
				t.Fatalf("client upload filename=%q want suffix %q", uploadName, tc.wantName)
			}
			if tc.name != "webp-named-png" && !strings.HasSuffix(uploadName, ".webp") {
				t.Fatalf("client did not convert to webp: %q", uploadName)
			}

			_, detail, err := api.AnswerQuestion(ctx, q.ID, "WebP 回答 "+tc.name, tc.path)
			if err != nil {
				t.Fatalf("AnswerQuestion: %v", err)
			}
			if detail == nil || len(detail.AnswerImages) != 1 {
				t.Fatalf("AnswerImages=%v", detail)
			}
			imgURL := detail.AnswerImages[0]
			if !strings.HasSuffix(imgURL, ".webp") {
				t.Fatalf("image URL should end with .webp, got %s", imgURL)
			}
			ct, got := fetchURLBytes(t, imgURL)
			if ct != "image/webp" {
				t.Fatalf("Content-Type=%q want image/webp (%s)", ct, imgURL)
			}
			if !isWebP(got) {
				t.Fatalf("downloaded bytes are not WebP: %x", got[:min(12, len(got))])
			}
			if !bytes.Equal(got, expected) {
				t.Fatalf("server re-encoded client upload: stored=%d client=%d (%s)", len(got), len(expected), imgURL)
			}
			t.Logf("PASS %s: client=%q (%d bytes) -> url=%s stored=passthrough", tc.name, uploadName, len(expected), imgURL)
		})
	}

	t.Run("chat_image", func(t *testing.T) {
		// 私聊默认关闭，先为箱主开启；发起私聊还要求提问者已登录。
		if err := api.UpdateFeature(ctx, map[string]interface{}{
			"feature": "chat", "enabled": true, "quota_limit": 0, "mode": "always",
		}); err != nil {
			t.Fatalf("enable chat: %v", err)
		}
		askerWeb := newEvalWebSession(base)
		if _, err := evalRegister(askerWeb, "wq"); err != nil {
			t.Fatalf("register asker: %v", err)
		}
		marker := "WebP 私聊测试 " + evalRandomHex(3)
		if _, _, err := evalAsk(askerWeb, user.Domain, marker, false, true); err != nil {
			t.Fatalf("start chat: %v", err)
		}
		list, err := api.ListChats(ctx, "", 50)
		if err != nil || list == nil {
			t.Fatalf("ListChats: %v", err)
		}
		convToken := ""
		for _, it := range list.Items {
			if strings.Contains(it.FirstMessage, marker) {
				convToken = it.Token
				break
			}
		}
		if convToken == "" {
			t.Fatalf("conversation not found for %q", marker)
		}
		uploadPath, _, cleanup := prepareUploadImage(pngPath)
		expected, err := os.ReadFile(uploadPath)
		cleanup()
		if err != nil {
			t.Fatalf("read prepared upload: %v", err)
		}
		msg, _, err := api.SendChatMessage(ctx, convToken, "", pngPath)
		if err != nil || msg == nil || len(msg.Images) != 1 {
			t.Fatalf("SendChatMessage: msg=%+v err=%v", msg, err)
		}
		imgURL := msg.Images[0]
		if !strings.HasSuffix(imgURL, ".webp") {
			t.Fatalf("chat image URL should end with .webp, got %s", imgURL)
		}
		ct, got := fetchURLBytes(t, imgURL)
		if ct != "image/webp" || !isWebP(got) {
			t.Fatalf("chat image content-type=%q webp=%v", ct, isWebP(got))
		}
		if !bytes.Equal(got, expected) {
			t.Fatalf("chat server re-encoded client upload: stored=%d client=%d", len(got), len(expected))
		}
		t.Logf("PASS chat_image: -> url=%s stored=passthrough", imgURL)
	})
}

func noisyImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	seed := uint32(987654321)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed ^= seed << 13
			seed ^= seed >> 17
			seed ^= seed << 5
			img.SetNRGBA(x, y, color.NRGBA{uint8(seed), uint8(seed >> 8), uint8(seed >> 16), 255})
		}
	}
	return img
}

func writeImageFile(path string, encode func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := encode(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func fetchURLBytes(t *testing.T, url string) (string, []byte) {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", url, resp.StatusCode)
	}
	return resp.Header.Get("Content-Type"), data
}

func isWebP(b []byte) bool {
	return len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP"
}
