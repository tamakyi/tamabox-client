package main

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"

	_ "golang.org/x/image/webp"
)

const (
	// 与主站 route/question/page.go 的 uploadImage 以及 internal/route/chat 的
	// MaxMessageImageSize 对齐，客户端不再允许选中 5–8MB 后才被服务端拒绝。
	maxUploadImageBytes  = 5 << 20
	maxUploadImageSide   = 4096
	maxUploadImagePixels = maxUploadImageSide * maxUploadImageSide
)

// validateUploadImageFile 在打开系统文件选择框后立即按服务端同样规则检查。
// 服务端仍会重新校验；这里只避免用户选完文件、填完回答后才收到远程错误。
func validateUploadImageFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("无法读取图片文件")
	}
	if info.Size() > maxUploadImageBytes {
		return fmt.Errorf("图片文件过大（不能超过 5MB）")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("无法读取图片文件")
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return fmt.Errorf("不支持的图片格式或文件已损坏（支持 PNG、JPEG、GIF、WebP）")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxUploadImagePixels {
		return fmt.Errorf("图片尺寸过大，最大支持 %d×%d 像素，请压缩后重新上传", maxUploadImageSide, maxUploadImageSide)
	}
	return nil
}
