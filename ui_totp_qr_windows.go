//go:build windows

package main

import (
	"bytes"
	"image"

	"github.com/lxn/walk"
	"github.com/skip2/go-qrcode"
)

// newTOTPQRImage 把服务端返回的 otpauth:// URI 渲染成二维码。
func newTOTPQRImage(uri string) (walk.Image, error) {
	png, err := qrcode.Encode(uri, qrcode.Medium, 256)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(png))
	if err != nil {
		return nil, err
	}
	return walk.NewBitmapFromImage(img)
}

// showTOTPQR 显示本次生成的待绑定密钥二维码。二维码只包含 otpauth URI，
// 不落盘；替换或清理时释放旧的位图。
func (s *settingsPage) showTOTPQR(uri string) error {
	img, err := newTOTPQRImage(uri)
	if err != nil {
		return err
	}
	if s.totpQRView == nil || s.totpQRBox == nil {
		img.Dispose()
		return nil
	}
	old := s.totpQRView.Image()
	if err := s.totpQRView.SetImage(img); err != nil {
		img.Dispose()
		return err
	}
	if old != nil {
		old.Dispose()
	}
	if s.totpSecretView != nil {
		s.totpSecretView.SetVisible(false)
	}
	s.totpQRBox.SetVisible(true)
	return nil
}

// clearTOTPQR 在开启/关闭两步验证、刷新设置或离开待绑定状态后收起二维码，
// 避免二维码和待绑定密钥继续停留在界面上。
func (s *settingsPage) clearTOTPQR() {
	if s.totpQRBox != nil {
		s.totpQRBox.SetVisible(false)
	}
	if s.totpQRView != nil {
		old := s.totpQRView.Image()
		if old != nil {
			_ = s.totpQRView.SetImage(nil)
			old.Dispose()
		}
	}
	s.totpPendingSecret = ""
	s.totpPendingURI = ""
	if s.totpSecretView != nil {
		s.totpSecretView.SetVisible(true)
	}
}

func (s *settingsPage) copyTOTPManual() {
	if s.totpPendingSecret == "" || s.totpPendingURI == "" {
		return
	}
	text := "密钥：" + s.totpPendingSecret + "\r\n\r\n" + s.totpPendingURI
	if err := walk.Clipboard().SetText(text); err != nil {
		showMessageBox(appTitle, "复制密钥失败："+err.Error())
		return
	}
	_ = s.totpStatus.SetText("已复制手动密钥与 otpauth 链接，可粘贴到验证器。")
}
