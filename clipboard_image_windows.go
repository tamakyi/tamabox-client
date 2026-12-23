//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/image/bmp"
)

var procKernel32GlobalSize = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalSize")

// clipboardPNG 读取剪贴板里的位图（CF_DIB / CF_DIBV5）并编码为 PNG。
// Windows 截图工具一般同时提供 CF_DIB；这里优先处理最常见的 24/32 位 DIB，
// 其他合法 BMP 变体再交给 x/image/bmp 兜底。
func clipboardPNG() ([]byte, error) {
	if !win.IsClipboardFormatAvailable(win.CF_DIB) && !win.IsClipboardFormatAvailable(win.CF_DIBV5) {
		return nil, errors.New("剪贴板里没有图片")
	}
	if !win.OpenClipboard(0) {
		return nil, errors.New("无法打开剪贴板")
	}
	defer win.CloseClipboard()

	var lastErr error
	for _, format := range []uint32{win.CF_DIB, win.CF_DIBV5} {
		if !win.IsClipboardFormatAvailable(format) {
			continue
		}
		h := win.GetClipboardData(format)
		if h == 0 {
			continue
		}
		raw, err := clipboardHandleBytes(h)
		if err != nil {
			lastErr = err
			continue
		}
		img, err := decodeClipboardImage(raw)
		if err != nil {
			lastErr = err
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			lastErr = err
			continue
		}
		return buf.Bytes(), nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("剪贴板图片格式无法识别")
}

func clipboardHandleBytes(h win.HANDLE) ([]byte, error) {
	mem := win.HGLOBAL(h)
	p := win.GlobalLock(mem)
	if p == nil {
		return nil, errors.New("无法读取剪贴板内存")
	}
	defer win.GlobalUnlock(mem)
	n, _, _ := procKernel32GlobalSize.Call(uintptr(mem))
	if n == 0 || n > 64<<20 {
		return nil, errors.New("剪贴板图片过大或无法读取")
	}
	return append([]byte(nil), unsafe.Slice((*byte)(p), int(n))...), nil
}

func decodeClipboardImage(raw []byte) (image.Image, error) {
	if len(raw) < 40 {
		return nil, errors.New("剪贴板图片数据不完整")
	}
	biSize := int(binary.LittleEndian.Uint32(raw[0:4]))
	w := int(int32(binary.LittleEndian.Uint32(raw[4:8])))
	hRaw := int(int32(binary.LittleEndian.Uint32(raw[8:12])))
	planes := binary.LittleEndian.Uint16(raw[12:14])
	bpp := int(binary.LittleEndian.Uint16(raw[14:16]))
	compression := binary.LittleEndian.Uint32(raw[16:20])
	topDown := hRaw < 0
	h := hRaw
	if topDown {
		h = -h
	}
	if biSize < 40 || biSize > len(raw) || w <= 0 || h <= 0 || w > 20000 || h > 20000 || planes != 1 {
		return nil, errors.New("剪贴板图片尺寸无效")
	}
	if bpp != 24 && bpp != 32 {
		return decodeClipboardBMP(raw)
	}
	stdMasks := compression == win.BI_BITFIELDS && (biSize > 40 || len(raw) >= 52)
	if compression != win.BI_RGB && !(compression == win.BI_BITFIELDS && stdMasks) {
		return decodeClipboardBMP(raw)
	}
	pixelOffset := biSize
	if compression == win.BI_BITFIELDS && biSize == 40 {
		pixelOffset += 12 // three DWORD masks follow BITMAPINFOHEADER
	}
	stride := ((w*bpp + 31) / 32) * 4
	if pixelOffset < 0 || stride <= 0 || pixelOffset+stride*h > len(raw) {
		return nil, errors.New("剪贴板图片数据长度不匹配")
	}
	pixels := raw[pixelOffset:]

	hasAlpha := false
	if bpp == 32 {
		for y := 0; y < h && !hasAlpha; y++ {
			row := pixels[y*stride:]
			for x := 0; x < w; x++ {
				if row[x*4+3] != 0 {
					hasAlpha = true
					break
				}
			}
		}
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srcY := y
		if !topDown {
			srcY = h - 1 - y
		}
		row := pixels[srcY*stride:]
		for x := 0; x < w; x++ {
			i := x * (bpp / 8)
			a := byte(0xff)
			if bpp == 32 {
				a = row[i+3]
				if !hasAlpha {
					a = 0xff
				}
			}
			out.SetNRGBA(x, y, color.NRGBA{R: row[i+2], G: row[i+1], B: row[i], A: a})
		}
	}
	return out, nil
}

func decodeClipboardBMP(raw []byte) (image.Image, error) {
	if len(raw) < 40 {
		return nil, errors.New("剪贴板图片数据不完整")
	}
	biSize := int(binary.LittleEndian.Uint32(raw[0:4]))
	bpp := int(binary.LittleEndian.Uint16(raw[14:16]))
	palette := 0
	if bpp <= 8 {
		used := int(binary.LittleEndian.Uint32(raw[32:36]))
		if used == 0 {
			used = 1 << bpp
		}
		palette = used * 4
	}
	offset := 14 + biSize + palette
	fileSize := 14 + len(raw)
	header := make([]byte, 14)
	copy(header, "BM")
	binary.LittleEndian.PutUint32(header[2:6], uint32(fileSize))
	binary.LittleEndian.PutUint32(header[10:14], uint32(offset))
	file := append(header, raw...)
	img, err := bmp.Decode(bytes.NewReader(file))
	if err != nil {
		return nil, errors.New("剪贴板图片格式无法识别（请使用 PNG/JPEG/GIF/WebP）")
	}
	return img, nil
}

func clipboardImageTempFile() (string, error) {
	raw, err := clipboardPNG()
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "tamabox-clipboard-*.png")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}
